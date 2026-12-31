package continuity

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"mvdan.cc/sh/v3/syntax"
)

// DefaultFileReadCapBytes bounds file reads performed during acceptance verification.
const DefaultFileReadCapBytes = 50_000

var (
	reFileMode      = regexp.MustCompile(`(?i)^file:(.+?)\s+(exists|non-empty)$`)
	reFileJSONValid = regexp.MustCompile(`(?i)^file:(.+?)\s+json-valid$`)
	reFileNameList  = regexp.MustCompile(`(?is)^file:([^\r\n]+?)\s+(json-keys|csv-columns|markdown-headings):([\s\S]*)$`)
	reFileWritten   = regexp.MustCompile(`(?i)^file_written:(.+)$`)
	reTestsPassed   = regexp.MustCompile(`(?i)^tests_passed:(.+)$`)
	reANSISGR       = regexp.MustCompile(`\x1b\[[0-9;:]*m`)
	reTestPassShape = regexp.MustCompile(`(?im)\b[1-9]\d*\s+passed\b|\ball tests passed\b`)
	reGoTestPass    = regexp.MustCompile(`(?m)^ok[ \t]+\S`)
	reGoTestZero    = regexp.MustCompile(`(?m)^(?:ok|\?)[ \t]+\S+[^\r\n]*\[(?:no test files|no tests to run)\][ \t]*\r?$`)
	reGoTestCase    = regexp.MustCompile(`(?m)^[ \t]*--- (PASS|FAIL|SKIP):`)
	reUnittestOK    = regexp.MustCompile(`(?m)^Ran ([1-9]\d*) tests? in [0-9]+(?:\.[0-9]+)?s\r?\n\r?\nOK(?: \(([^\r\n()]*)\))?[ \t]*\r?$`)
	reCargoOK       = regexp.MustCompile(`(?im)^[ \t]*test result: ok\.[ \t]+([0-9]+) passed;[ \t]+0 failed;`)
	reMavenSummary  = regexp.MustCompile(`(?m)Tests run:[ \t]*(\d+),[ \t]*Failures:[ \t]*(\d+),[ \t]*Errors:[ \t]*(\d+),[ \t]*Skipped:[ \t]*(\d+)`)
	reGradleSummary = regexp.MustCompile(`(?m)^[ \t]*(\d+) tests? completed(?:,[ \t]*(\d+) failed)?(?:,[ \t]*(\d+) skipped)?[ \t]*\r?$`)
	reTestZeroShape = regexp.MustCompile(`(?i)\b0\s+passed\b|\[no test files\]|\[no tests to run\]|\bRan 0 tests\b`)
	reTestFailShape = regexp.MustCompile(
		`(?im)\b[1-9]\d*[ \t]+failed\b|\b[1-9]\d*[ \t]+errors?\b|^FAILED\b|^ERROR\s+\S|test result: FAILED|^FAIL[ \t]+\S|\bBUILD FAILURE\b`,
	)
	reSafeExtraFlag = regexp.MustCompile(
		`^(-[vqxsl]+|-r\S*|-n\d*|-race|-count=\d+|--verbose|--quiet|--capture=\S+|--tb=\S+|--color=\S+` +
			`|--durations(?:=\S+)?|--disable-warnings|--strict-markers|--exitfirst|--showlocals|--maxfail=\d+)$`,
	)
	rePathLikeArg = regexp.MustCompile(`[/\\]|\.(?:py|jsx?|tsx?|go|rs|java|rb|php)$`)
	reGlobChars   = regexp.MustCompile(`[*?\[]`)
	reEnvAssign   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
)

var negatingFlags = map[string]struct{}{
	"--ignore":      {},
	"--ignore-glob": {},
	"--deselect":    {},
	"--exclude":     {},
	"--skip":        {},
	"--skip-file":   {},
	"-k":            {},
	"-m":            {},
	"-run":          {},
}

// ToolReceipt records one observed tool invocation collected during stage execution.
type ToolReceipt struct {
	ToolName         string `json:"tool_name"`
	Command          string `json:"command,omitempty"`
	Path             string `json:"path,omitempty"`
	ExitCode         int    `json:"exit_code"`
	Status           string `json:"status"`
	Output           string `json:"output"`
	CommandTruncated bool   `json:"command_truncated,omitempty"`
	ShellPersistent  *bool  `json:"shell_persistent,omitempty"`
}

// AcceptanceRequest holds acceptance criteria, workspace root, and observed tool receipts.
type AcceptanceRequest struct {
	Criteria                    []string
	WorkspaceDir                string
	Receipts                    []ToolReceipt
	RequireExplicitOneShotShell bool
	FileReadCapBytes            int
}

// AcceptanceLeaf reports the deterministic check status for one criterion.
type AcceptanceLeaf struct {
	Criterion string `json:"criterion"`
	Family    string `json:"family"`
	Checked   bool   `json:"checked"`
	Holds     bool   `json:"holds"`
	Detail    string `json:"detail"`
}

// AcceptanceVerdict aggregates deterministic code-level verification outcomes.
type AcceptanceVerdict struct {
	Leaves    []AcceptanceLeaf `json:"leaves"`
	Unchecked []string         `json:"unchecked,omitempty"`
	AllHold   bool             `json:"all_hold"`
}

// VerifyAcceptanceChecks anchors criteria to real files and observed tool receipts.
func VerifyAcceptanceChecks(req AcceptanceRequest) AcceptanceVerdict {
	readCap := req.FileReadCapBytes
	if readCap <= 0 {
		readCap = DefaultFileReadCapBytes
	}
	verdict := AcceptanceVerdict{AllHold: len(req.Criteria) > 0}
	for _, raw := range req.Criteria {
		crit := strings.TrimSpace(raw)
		if crit == "" {
			continue
		}
		var leaf AcceptanceLeaf
		switch {
		case reTestsPassed.MatchString(crit):
			cmd := strings.TrimSpace(reTestsPassed.FindStringSubmatch(crit)[1])
			leaf = checkTestsPassed(cmd, req.Receipts, req.WorkspaceDir, req.RequireExplicitOneShotShell)
		case reFileNameList.MatchString(crit):
			m := reFileNameList.FindStringSubmatch(crit)
			leaf = checkFileNameList(req.WorkspaceDir, m[1], strings.ToLower(m[2]), m[3], readCap)
		case reFileJSONValid.MatchString(crit):
			p := reFileJSONValid.FindStringSubmatch(crit)[1]
			leaf = checkFileJSON(req.WorkspaceDir, p, nil, readCap)
		case reFileMode.MatchString(crit):
			m := reFileMode.FindStringSubmatch(crit)
			leaf = checkFileBasic(req.WorkspaceDir, m[1], strings.ToLower(m[2]), readCap)
		case reFileWritten.MatchString(crit):
			p := reFileWritten.FindStringSubmatch(crit)[1]
			leaf = checkFileBasic(req.WorkspaceDir, p, "written", readCap)
		default:
			leaf = AcceptanceLeaf{
				Family:  "undecidable",
				Checked: false,
				Holds:   false,
				Detail:  "not deterministically checkable",
			}
		}
		leaf.Criterion = crit
		leaf.Detail = boundDetail(leaf.Detail)
		verdict.Leaves = append(verdict.Leaves, leaf)
		if !leaf.Checked {
			verdict.Unchecked = append(verdict.Unchecked, crit)
		}
		if !leaf.Checked || !leaf.Holds {
			verdict.AllHold = false
		}
	}
	if len(verdict.Leaves) == 0 {
		verdict.AllHold = false
	}
	return verdict
}

// SummarizeTestOutput classifies raw test runner output as passed, failed, or unverified.
func SummarizeTestOutput(output string) string {
	text := reANSISGR.ReplaceAllString(output, "")
	if reTestFailShape.MatchString(text) {
		return "failed"
	}
	if jvm := checkJVMTestCounts(text); jvm != "" {
		if jvm == "failed" {
			return "failed"
		}
		return "passed"
	}
	cleanedGo := reGoTestZero.ReplaceAllString(text, "")
	goOK := reGoTestPass.MatchString(cleanedGo) && goVerboseHasPass(cleanedGo)
	cargoOK := cargoSummaryPositive(text)
	unittestOK := unittestSummaryPositive(text)
	genericOK := reTestPassShape.MatchString(cleanedGo)

	if (goOK || cargoOK || unittestOK || genericOK) && !reTestZeroShape.MatchString(stripEmptyCargo(cleanedGo)) {
		return "passed"
	}
	return "unverified"
}

func goVerboseHasPass(text string) bool {
	matches := reGoTestCase.FindAllStringSubmatch(text, -1)
	if len(matches) == 0 {
		return true
	}
	for _, m := range matches {
		if len(m) > 1 && m[1] == "PASS" {
			return true
		}
	}
	return false
}

func cargoSummaryPositive(text string) bool {
	for _, m := range reCargoOK.FindAllStringSubmatch(text, -1) {
		n, err := strconv.Atoi(m[1])
		if err == nil && n > 0 {
			return true
		}
	}
	return false
}

func stripEmptyCargo(text string) string {
	if !cargoSummaryPositive(text) {
		return text
	}
	return reCargoOK.ReplaceAllStringFunc(text, func(s string) string {
		m := reCargoOK.FindStringSubmatch(s)
		if len(m) > 1 && m[1] == "0" {
			return ""
		}
		return s
	})
}

func unittestSummaryPositive(text string) bool {
	for _, m := range reUnittestOK.FindAllStringSubmatch(text, -1) {
		total, err := strconv.Atoi(m[1])
		if err != nil || total <= 0 {
			continue
		}
		skipped := 0
		if m[2] != "" {
			for _, field := range strings.Split(m[2], ",") {
				kv := strings.SplitN(strings.TrimSpace(field), "=", 2)
				if len(kv) == 2 && (kv[0] == "skipped" || kv[0] == "expected failures") {
					if v, err := strconv.Atoi(strings.TrimSpace(kv[1])); err == nil {
						skipped += v
					}
				}
			}
		}
		if total > skipped {
			return true
		}
	}
	return false
}

func checkJVMTestCounts(text string) string {
	positive := false
	for _, m := range reMavenSummary.FindAllStringSubmatch(text, -1) {
		total, _ := strconv.Atoi(m[1])
		failed, _ := strconv.Atoi(m[2])
		errs, _ := strconv.Atoi(m[3])
		skipped, _ := strconv.Atoi(m[4])
		if failed+errs+skipped > total {
			continue
		}
		if failed > 0 || errs > 0 {
			return "failed"
		}
		if total > skipped {
			positive = true
		}
	}
	for _, m := range reGradleSummary.FindAllStringSubmatch(text, -1) {
		total, _ := strconv.Atoi(m[1])
		failed, _ := strconv.Atoi(m[2])
		skipped, _ := strconv.Atoi(m[3])
		if failed+skipped > total {
			continue
		}
		if failed > 0 {
			return "failed"
		}
		if total > skipped {
			positive = true
		}
	}
	if positive {
		return "passed"
	}
	return ""
}

type parsedSegment struct {
	envs       map[string]string
	args       []string
	hasRedir   bool
	hasDynamic bool
}

type parsedChain struct {
	segments []parsedSegment
	ops      []string
	hasBg    bool
	unsafe   bool
}

func parseShellChain(cmd string) (*parsedChain, error) {
	parser := syntax.NewParser(syntax.Variant(syntax.LangBash))
	file, err := parser.Parse(strings.NewReader(cmd), "")
	if err != nil {
		return nil, err
	}
	chain := &parsedChain{}
	for i, stmt := range file.Stmts {
		if i > 0 {
			chain.ops = append(chain.ops, ";")
		}
		if stmt.Background || stmt.Coprocess {
			chain.hasBg = true
		}
		collectCommand(stmt.Cmd, len(stmt.Redirs) > 0, chain)
	}
	return chain, nil
}

func collectCommand(node syntax.Command, stmtRedir bool, out *parsedChain) {
	switch c := node.(type) {
	case *syntax.BinaryCmd:
		collectCommand(c.X.Cmd, len(c.X.Redirs) > 0, out)
		switch c.Op {
		case syntax.AndStmt:
			out.ops = append(out.ops, "&&")
		case syntax.OrStmt:
			out.ops = append(out.ops, "||")
		case syntax.Pipe, syntax.PipeAll:
			out.ops = append(out.ops, "|")
		default:
			out.unsafe = true
		}
		if c.X.Background || c.Y.Background {
			out.hasBg = true
		}
		collectCommand(c.Y.Cmd, len(c.Y.Redirs) > 0, out)
	case *syntax.CallExpr:
		seg := parsedSegment{envs: make(map[string]string), hasRedir: stmtRedir}
		for _, a := range c.Assigns {
			if a.Name == nil || a.Array != nil || a.Index != nil {
				seg.hasDynamic = true
				continue
			}
			val, dyn := wordLiteral(a.Value)
			if dyn {
				seg.hasDynamic = true
			}
			seg.envs[a.Name.Value] = val
		}
		for _, w := range c.Args {
			val, dyn := wordLiteral(w)
			if dyn {
				seg.hasDynamic = true
			}
			seg.args = append(seg.args, val)
		}
		out.segments = append(out.segments, seg)
	default:
		out.unsafe = true
	}
}

func wordLiteral(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	var b strings.Builder
	dynamic := false
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, dp := range p.Parts {
				if lit, ok := dp.(*syntax.Lit); ok {
					b.WriteString(lit.Value)
				} else {
					dynamic = true
				}
			}
		default:
			dynamic = true
		}
	}
	return b.String(), dynamic
}

func checkTestsPassed(expectedCmd string, receipts []ToolReceipt, workspaceDir string, requireOneShot bool) AcceptanceLeaf {
	leaf := AcceptanceLeaf{Family: "tests_passed"}
	expChain, err := parseShellChain(expectedCmd)
	if err != nil || expChain.unsafe || expChain.hasBg || len(expChain.segments) == 0 {
		leaf.Detail = "criterion command cannot be safely parsed"
		return leaf
	}

	type matchedReceipt struct {
		outcome string
		receipt ToolReceipt
		chain   *parsedChain
		start   int
	}
	var matches []matchedReceipt
	for _, r := range receipts {
		if !isShellReceipt(r) {
			continue
		}
		actChain, parseErr := parseShellChain(r.Command)
		if parseErr != nil {
			continue
		}
		success := receiptSucceeded(r)
		outcome, start := matchChains(expChain, actChain, success)
		if outcome == "match" && r.CommandTruncated {
			outcome = "unprovable"
		}
		if outcome != "no_match" {
			matches = append(matches, matchedReceipt{outcome: outcome, receipt: r, chain: actChain, start: start})
		}
	}
	if len(matches) == 0 {
		leaf.Detail = "no matching test command execution recorded"
		return leaf
	}
	latest := matches[len(matches)-1]
	if latest.outcome == "unprovable" {
		leaf.Detail = "matching command execution cannot be proven attributable"
		return leaf
	}
	if latest.receipt.ShellPersistent != nil && *latest.receipt.ShellPersistent {
		leaf.Detail = "persistent shell session cannot prove clean test execution state"
		return leaf
	}
	if requireOneShot && latest.receipt.ShellPersistent == nil {
		leaf.Detail = "shell provenance missing; one-shot shell required"
		return leaf
	}
	if !receiptSucceeded(latest.receipt) {
		leaf.Checked = true
		leaf.Detail = fmt.Sprintf("latest matching run failed (status=%s exit=%d)", latest.receipt.Status, latest.receipt.ExitCode)
		return leaf
	}
	if attrErr := verifyOutputAttribution(latest.chain, workspaceDir); attrErr != "" {
		leaf.Detail = attrErr
		return leaf
	}
	switch SummarizeTestOutput(latest.receipt.Output) {
	case "passed":
		leaf.Checked = true
		leaf.Holds = true
		leaf.Detail = "recorded tool receipt proves passing test summary"
	case "failed":
		leaf.Checked = true
		leaf.Detail = "recorded output carries a failing test summary"
	default:
		leaf.Detail = "matching run recorded no test-runner pass summary"
	}
	return leaf
}

func isShellReceipt(r ToolReceipt) bool {
	if strings.TrimSpace(r.Command) == "" {
		return false
	}
	name := strings.ToLower(strings.TrimSpace(r.ToolName))
	if name == "" {
		return true
	}
	return name == "bash" || name == "shell" || name == "exec" || name == "run_command" || strings.Contains(name, "shell")
}

func receiptSucceeded(r ToolReceipt) bool {
	st := strings.ToLower(strings.TrimSpace(r.Status))
	if st != "" && st != "success" && st != "succeeded" && st != "ok" {
		return false
	}
	return r.ExitCode == 0
}

func matchChains(exp, act *parsedChain, executedSuccess bool) (string, int) {
	if act.unsafe || act.hasBg || len(act.segments) < len(exp.segments) {
		return "no_match", -1
	}
	span := len(exp.segments)
	sawUnprovable := false
	for start := 0; start <= len(act.segments)-span; start++ {
		polluted := false
		for i := 0; i < start; i++ {
			if segmentPollutesState(act.segments[i]) {
				polluted = true
				break
			}
		}
		if polluted {
			sawUnprovable = true
			continue
		}
		allMatch := true
		anyUnprovable := false
		for i := 0; i < span; i++ {
			res := matchSegment(exp.segments[i], act.segments[start+i])
			if res == "no_match" {
				allMatch = false
				break
			}
			if res == "unprovable" {
				anyUnprovable = true
			}
		}
		if !allMatch {
			continue
		}
		if anyUnprovable || start+span != len(act.segments) {
			sawUnprovable = true
			continue
		}
		opsBefore := act.ops[:start]
		opsWithin := act.ops[start : start+span-1]
		if !connectorsPreserved(exp.ops, opsWithin, executedSuccess) ||
			!spanAttributable(opsBefore, opsWithin, executedSuccess) {
			sawUnprovable = true
			continue
		}
		return "match", start
	}
	if sawUnprovable {
		return "unprovable", -1
	}
	return "no_match", -1
}

func segmentPollutesState(seg parsedSegment) bool {
	if len(seg.envs) > 0 || seg.hasDynamic {
		return true
	}
	if len(seg.args) == 0 {
		return false
	}
	base := filepath.Base(seg.args[0])
	return base == "export" || base == "unset" || base == "source" || base == "." || base == "eval" || base == "alias"
}

func matchSegment(exp, act parsedSegment) string {
	if exp.hasDynamic || act.hasDynamic {
		return "unprovable"
	}
	if !mapsEqual(exp.envs, act.envs) {
		return "unprovable"
	}
	if len(exp.args) == 0 || len(act.args) == 0 {
		return "no_match"
	}
	if !executablesMatch(exp.args[0], act.args[0]) {
		return "no_match"
	}
	consumed := map[int]bool{0: true}
	idx := 1
	for _, want := range exp.args[1:] {
		found := false
		for idx < len(act.args) {
			if act.args[idx] == want && !isNegatedToken(act.args, idx) {
				consumed[idx] = true
				idx++
				found = true
				break
			}
			idx++
		}
		if !found {
			return "no_match"
		}
	}
	scoped := criterionScopesSelection(exp.args)
	for pos, tok := range act.args {
		if consumed[pos] {
			continue
		}
		if reGlobChars.MatchString(tok) || reEnvAssign.MatchString(tok) {
			return "unprovable"
		}
		if isNegatingFlag(tok) {
			return "unprovable"
		}
		if strings.HasPrefix(tok, "-") {
			if !reSafeExtraFlag.MatchString(tok) {
				return "unprovable"
			}
			continue
		}
		if !scoped {
			return "unprovable"
		}
	}
	return "match"
}

func executablesMatch(expExe, actExe string) bool {
	if expExe == actExe {
		return true
	}
	if strings.Contains(expExe, "..") || strings.Contains(actExe, "..") {
		return false
	}
	if strings.ContainsAny(expExe, `/\`) {
		if !strings.ContainsAny(actExe, `/\`) {
			return false
		}
		return filepath.Clean(expExe) == filepath.Clean(actExe)
	}
	return filepath.Base(expExe) == filepath.Base(actExe)
}

func isNegatingFlag(tok string) bool {
	if _, ok := negatingFlags[tok]; ok {
		return true
	}
	for flag := range negatingFlags {
		if strings.HasPrefix(tok, flag+"=") {
			return true
		}
	}
	return false
}

func isNegatedToken(args []string, pos int) bool {
	if isNegatingFlag(args[pos]) {
		return true
	}
	if pos > 0 {
		if _, ok := negatingFlags[args[pos-1]]; ok {
			return true
		}
	}
	return false
}

func criterionScopesSelection(args []string) bool {
	for _, tok := range args[1:] {
		if strings.HasPrefix(tok, "-") {
			continue
		}
		if rePathLikeArg.MatchString(tok) {
			return true
		}
	}
	return false
}

func connectorsPreserved(expOps, actOps []string, success bool) bool {
	if len(expOps) != len(actOps) {
		return false
	}
	for i := range expOps {
		if expOps[i] == actOps[i] {
			continue
		}
		if expOps[i] == ";" && actOps[i] == "&&" && success {
			continue
		}
		return false
	}
	return true
}

func spanAttributable(opsBefore, opsWithin []string, success bool) bool {
	for _, op := range opsWithin {
		if op == ";" || (op == "&&" && success) {
			continue
		}
		return false
	}
	for _, op := range opsBefore {
		if op == ";" || (op == "&&" && success) || (op == "||" && !success) {
			continue
		}
		return false
	}
	return true
}

func verifyOutputAttribution(chain *parsedChain, workspaceDir string) string {
	last := chain.segments[len(chain.segments)-1]
	if last.hasRedir {
		return "matched command redirects output; recorded stdout is not attributable"
	}
	for _, seg := range chain.segments[:len(chain.segments)-1] {
		if !isSilentPrefixSegment(seg, workspaceDir) {
			return "preceding command is not provably silent; output may be forged"
		}
	}
	return ""
}

func isSilentPrefixSegment(seg parsedSegment, workspaceDir string) bool {
	if seg.hasDynamic || len(seg.envs) > 0 || seg.hasRedir {
		return false
	}
	if len(seg.args) == 0 {
		return false
	}
	if filepath.Base(seg.args[0]) != "cd" || len(seg.args) != 2 {
		return false
	}
	target := seg.args[1]
	if target == "" || target == "-" || strings.HasPrefix(target, "~") || reGlobChars.MatchString(target) {
		return false
	}
	if SummarizeTestOutput(target) != "unverified" {
		return false
	}
	if slices.Contains(strings.Split(strings.ReplaceAll(target, `\`, "/"), "/"), "..") {
		return false
	}
	if filepath.IsAbs(target) && workspaceDir != "" {
		return isWithinRoot(workspaceDir, target)
	}
	return !filepath.IsAbs(target)
}

func resolveScopedFile(workspaceDir, relOrAbs string) (string, error) {
	if strings.TrimSpace(workspaceDir) == "" {
		return "", errors.New("workspace directory unavailable")
	}
	raw := strings.TrimSpace(relOrAbs)
	if raw == "" {
		return "", errors.New("empty file path")
	}
	rootAbs, err := filepath.Abs(workspaceDir)
	if err != nil {
		return "", err
	}
	rootCanon, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		rootCanon = rootAbs
	}
	cand := raw
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(rootAbs, cand)
	}
	candAbs, err := filepath.Abs(cand)
	if err != nil {
		return "", err
	}
	if !isWithinRoot(rootAbs, candAbs) {
		return "", errors.New("path escapes workspace")
	}
	if _, err := os.Lstat(candAbs); err != nil {
		return candAbs, err
	}
	candCanon, err := filepath.EvalSymlinks(candAbs)
	if err != nil {
		return "", err
	}
	if !isWithinRoot(rootCanon, candCanon) {
		return "", errors.New("symlink escapes workspace")
	}
	return candCanon, nil
}

func isWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator)))
}

func readBoundedRegularFile(path string, capBytes int) ([]byte, int64, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, false, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, false, errors.New("not a regular file")
	}
	if info.Size() > int64(capBytes) {
		return nil, info.Size(), true, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, info.Size(), false, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(capBytes)+1))
	if err != nil {
		return nil, info.Size(), false, err
	}
	if len(data) > capBytes {
		return nil, int64(len(data)), true, nil
	}
	return data, int64(len(data)), false, nil
}

func checkFileBasic(workspaceDir, path, mode string, capBytes int) AcceptanceLeaf {
	family := "file_" + strings.ReplaceAll(mode, "-", "_")
	leaf := AcceptanceLeaf{Family: family}
	resolved, err := resolveScopedFile(workspaceDir, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			leaf.Checked = true
			leaf.Detail = "file does not exist"
			return leaf
		}
		leaf.Detail = err.Error()
		return leaf
	}
	data, size, oversized, err := readBoundedRegularFile(resolved, capBytes)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			leaf.Checked = true
			leaf.Detail = "file does not exist"
			return leaf
		}
		leaf.Detail = err.Error()
		return leaf
	}
	leaf.Checked = true
	switch mode {
	case "exists":
		leaf.Holds = true
		leaf.Detail = fmt.Sprintf("exists, %d bytes", size)
	case "non-empty":
		leaf.Holds = size > 0
		if leaf.Holds {
			leaf.Detail = fmt.Sprintf("%d bytes", size)
		} else {
			leaf.Detail = "file is empty"
		}
	case "written":
		if oversized {
			f, openErr := os.Open(resolved)
			if openErr != nil {
				leaf.Checked = false
				leaf.Detail = "bounded open probe failed"
				return leaf
			}
			var buf [1]byte
			_, _ = f.Read(buf[:])
			_ = f.Close()
		} else {
			_ = data
		}
		leaf.Holds = true
		leaf.Detail = fmt.Sprintf("read-back ok, %d bytes", size)
	}
	return leaf
}

func checkFileJSON(workspaceDir, path string, reqKeys []string, capBytes int) AcceptanceLeaf {
	family := "file_json_valid"
	if reqKeys != nil {
		family = "file_json_keys"
	}
	leaf := AcceptanceLeaf{Family: family}
	resolved, err := resolveScopedFile(workspaceDir, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			leaf.Checked = true
			leaf.Detail = "file does not exist"
			return leaf
		}
		leaf.Detail = err.Error()
		return leaf
	}
	data, _, oversized, err := readBoundedRegularFile(resolved, capBytes)
	if err != nil {
		leaf.Detail = err.Error()
		return leaf
	}
	if oversized {
		leaf.Detail = "file exceeds bounded read cap"
		return leaf
	}
	leaf.Checked = true
	if !utf8.Valid(data) {
		leaf.Detail = "invalid UTF-8 JSON"
		return leaf
	}
	var doc any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		leaf.Detail = "invalid JSON syntax"
		return leaf
	}
	if reqKeys != nil {
		obj, ok := doc.(map[string]any)
		if !ok {
			leaf.Detail = "JSON root is not an object"
			return leaf
		}
		var missing []string
		for _, k := range reqKeys {
			if _, exists := obj[k]; !exists {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			leaf.Detail = fmt.Sprintf("missing JSON keys: %v", missing)
			return leaf
		}
		leaf.Holds = true
		leaf.Detail = "JSON object contains all required keys"
		return leaf
	}
	leaf.Holds = true
	leaf.Detail = fmt.Sprintf("valid JSON, %d bytes", len(data))
	return leaf
}

func checkFileNameList(workspaceDir, path, op, payload string, capBytes int) AcceptanceLeaf {
	var names []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(payload)), &names); err != nil || len(names) == 0 {
		return AcceptanceLeaf{
			Family: "file_" + strings.ReplaceAll(op, "-", "_"),
			Detail: "expected non-empty JSON string array",
		}
	}
	switch op {
	case "json-keys":
		return checkFileJSON(workspaceDir, path, names, capBytes)
	case "csv-columns":
		return checkFileCSV(workspaceDir, path, names, capBytes)
	case "markdown-headings":
		return checkFileMarkdownHeadings(workspaceDir, path, names, capBytes)
	default:
		return AcceptanceLeaf{Family: "undecidable", Detail: "unsupported file criterion"}
	}
}

func checkFileCSV(workspaceDir, path string, cols []string, capBytes int) AcceptanceLeaf {
	leaf := AcceptanceLeaf{Family: "file_csv_columns"}
	resolved, err := resolveScopedFile(workspaceDir, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			leaf.Checked = true
			leaf.Detail = "file does not exist"
			return leaf
		}
		leaf.Detail = err.Error()
		return leaf
	}
	data, _, oversized, err := readBoundedRegularFile(resolved, capBytes)
	if err != nil || oversized {
		leaf.Detail = "bounded CSV read unavailable"
		return leaf
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	leaf.Checked = true
	if !utf8.Valid(data) {
		leaf.Detail = "invalid UTF-8 CSV"
		return leaf
	}
	header, err := csv.NewReader(bytes.NewReader(data)).Read()
	if err != nil || len(header) == 0 {
		leaf.Detail = "invalid or empty CSV header"
		return leaf
	}
	present := make(map[string]bool, len(header))
	for _, h := range header {
		present[h] = true
	}
	for _, want := range cols {
		if !present[want] {
			leaf.Detail = fmt.Sprintf("CSV missing column %q", want)
			return leaf
		}
	}
	leaf.Holds = true
	leaf.Detail = "CSV header contains required columns"
	return leaf
}

func checkFileMarkdownHeadings(workspaceDir, path string, want []string, capBytes int) AcceptanceLeaf {
	leaf := AcceptanceLeaf{Family: "file_markdown_headings"}
	resolved, err := resolveScopedFile(workspaceDir, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			leaf.Checked = true
			leaf.Detail = "file does not exist"
			return leaf
		}
		leaf.Detail = err.Error()
		return leaf
	}
	data, _, oversized, err := readBoundedRegularFile(resolved, capBytes)
	if err != nil || oversized {
		leaf.Detail = "bounded Markdown read unavailable"
		return leaf
	}
	leaf.Checked = true
	if !utf8.Valid(data) {
		leaf.Detail = "invalid UTF-8 Markdown"
		return leaf
	}
	found := extractATXHeadings(string(data))
	for _, h := range want {
		if !found[h] {
			leaf.Detail = fmt.Sprintf("Markdown missing heading %q", h)
			return leaf
		}
	}
	leaf.Holds = true
	leaf.Detail = "Markdown contains all required headings"
	return leaf
}

func extractATXHeadings(text string) map[string]bool {
	out := make(map[string]bool)
	inFence := false
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence || !strings.HasPrefix(trimmed, "#") {
			continue
		}
		heading := strings.TrimSpace(strings.TrimLeft(trimmed, "#"))
		heading = strings.TrimSpace(strings.TrimRight(heading, "#"))
		if heading != "" {
			out[heading] = true
		}
	}
	return out
}

func mapsEqual(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

func boundDetail(s string) string {
	cleaned := strings.Join(strings.Fields(s), " ")
	runes := []rune(cleaned)
	if len(runes) <= 160 {
		return cleaned
	}
	return string(runes[:157]) + "..."
}
