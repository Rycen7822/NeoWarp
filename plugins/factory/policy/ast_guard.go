package policy

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// ASTDecision captures the verdict of read-only shell AST inspection.
type ASTDecision struct {
	Allowed     bool   `json:"allowed"`
	Reason      string `json:"reason,omitempty"`
	BlockedNode string `json:"blocked_node,omitempty"`
}

// ASTGuard enforces read-only shell commands for orchestrator stages using mvdan.cc/sh/v3/syntax.
type ASTGuard struct {
	maxDepth int
}

// NewASTGuard constructs a read-only shell AST guard for foreman and architect stages.
func NewASTGuard() *ASTGuard {
	return &ASTGuard{maxDepth: 8}
}

var (
	readonlyUtilityAllowlist = map[string]bool{
		"basename": true, "cat": true, "cmp": true, "cut": true, "date": true,
		"df": true, "diff": true, "dirname": true, "du": true, "echo": true,
		"egrep": true, "false": true, "fd": true, "fgrep": true, "file": true,
		"grep": true, "head": true, "ls": true, "md5sum": true, "printenv": true,
		"printf": true, "ps": true, "pwd": true, "readlink": true, "realpath": true,
		"rg": true, "sha256sum": true, "shasum": true, "stat": true, "tail": true,
		"test": true, "[": true, "tr": true, "tree": true, "true": true,
		"uname": true, "uniq": true, "wc": true, "which": true,
	}
	readonlyGitSubcommands = map[string]bool{
		"annotate": true, "blame": true, "cat-file": true, "check-attr": true,
		"check-ignore": true, "check-ref-format": true, "cherry": true,
		"count-objects": true, "describe": true, "diff": true, "diff-files": true,
		"diff-index": true, "diff-tree": true, "for-each-ref": true, "fsck": true,
		"grep": true, "help": true, "log": true, "ls-files": true, "ls-remote": true,
		"ls-tree": true, "merge-base": true, "merge-tree": true, "name-rev": true,
		"patch-id": true, "range-diff": true, "rev-list": true, "rev-parse": true,
		"shortlog": true, "show": true, "show-branch": true, "show-ref": true,
		"status": true, "var": true, "verify-commit": true, "verify-tag": true,
		"version": true, "whatchanged": true,
	}
	readonlyGitActions = map[string][]string{
		"bisect":          {"log", "view"},
		"lfs":             {"env", "ls-files", "status"},
		"notes":           {"", "list", "show"},
		"reflog":          {"", "show", "exists"},
		"remote":          {"", "get-url", "show"},
		"sparse-checkout": {"list"},
		"stash":           {"list", "show"},
		"submodule":       {"", "status", "summary"},
		"worktree":        {"list"},
	}
	readonlyGHSubcommands = map[string][]string{
		"pr":       {"view", "list", "diff", "checks", "status"},
		"issue":    {"view", "list", "status"},
		"repo":     {"view", "list"},
		"run":      {"view", "list"},
		"workflow": {"view", "list"},
		"release":  {"view", "list"},
		"auth":     {"status"},
		"search":   {"code", "commits", "issues", "prs", "repos"},
		"status":   {""},
	}
	reGraphQLRead = regexp.MustCompile(`^(\s|#[^\n]*\n)*(query\b|fragment\b|\{)`)
)

// IsOrchestratorReadOnlyRole reports whether stageRole is constrained to read-only shell commands.
func IsOrchestratorReadOnlyRole(stageRole string) bool {
	switch strings.ToLower(strings.TrimSpace(stageRole)) {
	case "foreman", "architect", "orchestrator", "planner", "triage":
		return true
	default:
		return false
	}
}

// CheckStageCommand enforces the read-only AST guard for orchestrator roles and passes non-orchestrator roles.
func (g *ASTGuard) CheckStageCommand(stageRole, command string) ASTDecision {
	if !IsOrchestratorReadOnlyRole(stageRole) {
		return ASTDecision{Allowed: true}
	}
	return g.CheckCommand(command)
}

// CheckCommand parses command as a bash AST and rejects any mutation, substitution, or unsafe redirection.
func (g *ASTGuard) CheckCommand(command string) ASTDecision {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return ASTDecision{Allowed: false, Reason: "empty shell command rejected fail-closed", BlockedNode: "empty"}
	}
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(trimmed), "")
	if err != nil {
		return ASTDecision{
			Allowed:     false,
			Reason:      fmt.Sprintf("failed to parse bash AST (fail-closed): %v", err),
			BlockedNode: "parse_error",
		}
	}
	if len(file.Stmts) == 0 {
		return ASTDecision{Allowed: false, Reason: "no executable statements in command", BlockedNode: "empty"}
	}
	for _, stmt := range file.Stmts {
		if dec := g.checkStmt(stmt, 0); !dec.Allowed {
			return dec
		}
	}
	return ASTDecision{Allowed: true}
}

func (g *ASTGuard) checkStmt(stmt *syntax.Stmt, depth int) ASTDecision {
	if stmt == nil {
		return ASTDecision{Allowed: true}
	}
	if depth > g.maxDepth {
		return ASTDecision{Allowed: false, Reason: "shell nesting depth exceeded", BlockedNode: "depth"}
	}
	if stmt.Background {
		return ASTDecision{Allowed: false, Reason: "background execution is disallowed in read-only stages", BlockedNode: "background"}
	}
	for _, r := range stmt.Redirs {
		if dec := g.checkRedirect(r); !dec.Allowed {
			return dec
		}
	}
	if stmt.Cmd == nil {
		return ASTDecision{Allowed: true}
	}
	return g.checkCmd(stmt.Cmd, depth)
}

func (g *ASTGuard) checkCmd(cmd syntax.Command, depth int) ASTDecision {
	switch c := cmd.(type) {
	case *syntax.CallExpr:
		return g.checkCallExpr(c)
	case *syntax.BinaryCmd:
		if dec := g.checkStmt(c.X, depth+1); !dec.Allowed {
			return dec
		}
		return g.checkStmt(c.Y, depth+1)
	case *syntax.Subshell:
		for _, s := range c.Stmts {
			if dec := g.checkStmt(s, depth+1); !dec.Allowed {
				return dec
			}
		}
		return ASTDecision{Allowed: true}
	case *syntax.Block:
		for _, s := range c.Stmts {
			if dec := g.checkStmt(s, depth+1); !dec.Allowed {
				return dec
			}
		}
		return ASTDecision{Allowed: true}
	case *syntax.IfClause:
		for _, s := range c.Cond {
			if dec := g.checkStmt(s, depth+1); !dec.Allowed {
				return dec
			}
		}
		for _, s := range c.Then {
			if dec := g.checkStmt(s, depth+1); !dec.Allowed {
				return dec
			}
		}
		if c.Else != nil {
			return g.checkCmd(c.Else, depth+1)
		}
		return ASTDecision{Allowed: true}
	case *syntax.TestClause:
		if dec := g.checkWordSubstInNode(c); !dec.Allowed {
			return dec
		}
		return ASTDecision{Allowed: true}
	case *syntax.TimeClause:
		return g.checkStmt(c.Stmt, depth+1)
	default:
		return ASTDecision{
			Allowed:     false,
			Reason:      fmt.Sprintf("shell construct %T is disallowed in read-only orchestrator stages", cmd),
			BlockedNode: fmt.Sprintf("%T", cmd),
		}
	}
}

func (g *ASTGuard) checkRedirect(r *syntax.Redirect) ASTDecision {
	if r == nil {
		return ASTDecision{Allowed: true}
	}
	if dec := g.checkWordSubstInNode(r); !dec.Allowed {
		return dec
	}
	switch r.Op {
	case syntax.RdrIn, syntax.DplIn, syntax.Hdoc, syntax.DashHdoc, syntax.WordHdoc:
		return ASTDecision{Allowed: true}
	case syntax.DplOut:
		target, ok := staticWord(r.Word)
		if ok && (target == "-" || strings.Trim(target, "0123456789") == "") {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "output redirection is disallowed in read-only stages", BlockedNode: "redirect"}
	case syntax.RdrOut, syntax.AppOut, syntax.ClbOut, syntax.RdrInOut, syntax.RdrAll, syntax.AppAll:
		target, ok := staticWord(r.Word)
		if ok && target == "/dev/null" {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "file write redirection is disallowed in read-only stages", BlockedNode: "redirect"}
	default:
		return ASTDecision{Allowed: false, Reason: "unsupported redirection rejected fail-closed", BlockedNode: "redirect"}
	}
}

func (g *ASTGuard) checkWordSubstInNode(node syntax.Node) ASTDecision {
	decision := ASTDecision{Allowed: true}
	syntax.Walk(node, func(n syntax.Node) bool {
		if !decision.Allowed {
			return false
		}
		switch n.(type) {
		case *syntax.CmdSubst:
			decision = ASTDecision{
				Allowed:     false,
				Reason:      "command substitution $(...) / backticks are disallowed in read-only stages",
				BlockedNode: "cmd_subst",
			}
			return false
		case *syntax.ProcSubst:
			decision = ASTDecision{
				Allowed:     false,
				Reason:      "process substitution <(...)/(...) is disallowed in read-only stages",
				BlockedNode: "proc_subst",
			}
			return false
		}
		return true
	})
	return decision
}

func (g *ASTGuard) checkCallExpr(call *syntax.CallExpr) ASTDecision {
	if dec := g.checkWordSubstInNode(call); !dec.Allowed {
		return dec
	}
	if len(call.Args) == 0 {
		return ASTDecision{Allowed: false, Reason: "bare variable assignments without a read-only command are disallowed", BlockedNode: "assign"}
	}
	if len(call.Assigns) > 0 {
		for _, a := range call.Assigns {
			if a.Name != nil && isDangerousEnvOverride(a.Name.Value) {
				return ASTDecision{
					Allowed:     false,
					Reason:      fmt.Sprintf("environment override %s is disallowed in read-only stages", a.Name.Value),
					BlockedNode: "env_assign",
				}
			}
		}
	}
	progRaw, ok := staticWord(call.Args[0])
	if !ok || strings.TrimSpace(progRaw) == "" {
		return ASTDecision{
			Allowed:     false,
			Reason:      "dynamic or variable command name is disallowed in read-only stages",
			BlockedNode: "dynamic_cmd",
		}
	}
	prog := strings.ToLower(filepath.Base(progRaw))
	args := make([]string, 0, len(call.Args)-1)
	for _, w := range call.Args[1:] {
		val, known := staticWord(w)
		if !known {
			args = append(args, "<dynamic>")
		} else {
			args = append(args, val)
		}
	}

	switch prog {
	case "git":
		return checkReadOnlyGit(args)
	case "gh":
		return checkReadOnlyGH(args)
	case "cd":
		return ASTDecision{Allowed: true}
	case "find":
		return checkReadOnlyFind(args)
	case "sed":
		return checkReadOnlySed(args)
	case "sort":
		return checkReadOnlySort(args)
	case "env":
		if len(args) == 0 {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "env command execution wrapper is disallowed in read-only stages", BlockedNode: "env"}
	default:
		if readonlyUtilityAllowlist[prog] {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{
			Allowed:     false,
			Reason:      fmt.Sprintf("command %q is not in the read-only orchestrator allowlist", prog),
			BlockedNode: prog,
		}
	}
}

func checkReadOnlyGit(args []string) ASTDecision {
	i := 0
	for i < len(args) && strings.HasPrefix(args[i], "-") {
		flag := args[i]
		switch flag {
		case "-C", "--git-dir", "--work-tree", "--namespace":
			i += 2
		case "-c", "--config-env":
			return ASTDecision{Allowed: false, Reason: "git -c/--config-env overrides are disallowed in read-only stages", BlockedNode: "git"}
		case "--version", "--help", "-h", "-v":
			return ASTDecision{Allowed: true}
		default:
			if strings.HasPrefix(flag, "-c") || strings.HasPrefix(flag, "--config-env=") {
				return ASTDecision{Allowed: false, Reason: "git config overrides are disallowed in read-only stages", BlockedNode: "git"}
			}
			i++
		}
	}
	if i >= len(args) {
		return ASTDecision{Allowed: true}
	}
	sub := args[i]
	rest := args[i+1:]
	if sub == "<dynamic>" {
		return ASTDecision{Allowed: false, Reason: "dynamic git subcommand is disallowed", BlockedNode: "git"}
	}
	if slices.Contains(rest, "--help") || slices.Contains(rest, "-h") {
		return ASTDecision{Allowed: true}
	}
	if readonlyGitSubcommands[sub] {
		for _, a := range rest {
			if a == "-o" || a == "--output" || strings.HasPrefix(a, "--output=") {
				return ASTDecision{Allowed: false, Reason: "git output-to-file flag is disallowed in read-only stages", BlockedNode: "git"}
			}
		}
		return ASTDecision{Allowed: true}
	}
	if actions, ok := readonlyGitActions[sub]; ok {
		ops := positionalOperands(rest)
		action := ""
		if len(ops) > 0 {
			action = ops[0]
		}
		if slices.Contains(actions, action) {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: fmt.Sprintf("mutating git %s %s is disallowed", sub, action), BlockedNode: "git"}
	}
	ops := positionalOperands(rest)
	switch sub {
	case "branch":
		for _, a := range rest {
			switch a {
			case "-d", "-D", "-m", "-M", "-c", "-C", "-f", "-u", "--delete", "--move", "--copy", "--force",
				"--set-upstream-to", "--unset-upstream", "--edit-description":
				return ASTDecision{Allowed: false, Reason: "mutating git branch flag is disallowed", BlockedNode: "git"}
			}
		}
		listing := hasAnyFlag(rest, "-l", "--list", "-a", "--all", "-r", "--remotes", "--show-current", "--contains", "--merged", "--no-merged")
		if len(ops) == 0 || listing {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "creating a branch via git branch is disallowed", BlockedNode: "git"}
	case "tag":
		for _, a := range rest {
			switch a {
			case "-d", "-a", "-s", "-m", "-f", "-F", "-u", "--delete", "--annotate", "--sign", "--force":
				return ASTDecision{Allowed: false, Reason: "mutating git tag flag is disallowed", BlockedNode: "git"}
			}
		}
		listing := hasAnyFlag(rest, "-l", "--list", "-n", "-v", "--verify")
		if len(ops) == 0 || listing {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "creating a git tag is disallowed", BlockedNode: "git"}
	case "config":
		if len(ops) > 0 && (ops[0] == "get" || ops[0] == "list") {
			return ASTDecision{Allowed: true}
		}
		if hasAnyFlag(rest, "--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l") &&
			!hasAnyFlag(rest, "--unset", "--unset-all", "--add", "--replace-all", "--edit", "-e", "--remove-section", "--rename-section") {
			return ASTDecision{Allowed: true}
		}
		return ASTDecision{Allowed: false, Reason: "mutating git config is disallowed", BlockedNode: "git"}
	default:
		return ASTDecision{
			Allowed:     false,
			Reason:      fmt.Sprintf("mutating git subcommand %q is disallowed in read-only orchestrator stages", sub),
			BlockedNode: "git " + sub,
		}
	}
}

func checkReadOnlyGH(args []string) ASTDecision {
	ops := positionalOperandsWithValued(args, "-R", "--repo")
	if len(ops) == 0 {
		return ASTDecision{Allowed: true}
	}
	group := ops[0]
	if group == "<dynamic>" {
		return ASTDecision{Allowed: false, Reason: "dynamic gh subcommand is disallowed", BlockedNode: "gh"}
	}
	if group == "api" {
		return checkReadOnlyGHAPI(args)
	}
	allowedActions, ok := readonlyGHSubcommands[group]
	if !ok {
		return ASTDecision{
			Allowed:     false,
			Reason:      fmt.Sprintf("gh %s is disallowed in read-only orchestrator stages", group),
			BlockedNode: "gh " + group,
		}
	}
	action := ""
	if len(ops) > 1 {
		action = ops[1]
	}
	if slices.Contains(allowedActions, action) {
		return ASTDecision{Allowed: true}
	}
	return ASTDecision{
		Allowed:     false,
		Reason:      fmt.Sprintf("gh %s %s mutates remote state and is disallowed in read-only stages", group, action),
		BlockedNode: "gh " + group + " " + action,
	}
}

func checkReadOnlyGHAPI(args []string) ASTDecision {
	method := ""
	hasBody := false
	hasMutation := false
	readsGraphQL := false
	opaque := false
	endpoint := ""

	for i := 0; i < len(args); i++ {
		tok := args[i]
		if strings.Contains(strings.ToLower(tok), "mutation") {
			hasMutation = true
		}
		if !strings.HasPrefix(tok, "-") {
			if tok != "api" && endpoint == "" {
				ep := strings.TrimPrefix(tok, "https://api.github.com")
				ep, _, _ = strings.Cut(ep, "?")
				endpoint = "/" + strings.Trim(ep, "/")
			}
			continue
		}
		flag, attached, hasEq := strings.Cut(tok, "=")
		if !hasEq && len(tok) > 2 && tok[0] == '-' && tok[1] != '-' {
			flag, attached = tok[:2], tok[2:]
		}
		switch flag {
		case "-X", "--method":
			if attached == "" && i+1 < len(args) {
				i++
				attached = args[i]
			}
			method = strings.ToUpper(attached)
		case "-f", "-F", "--field", "--raw-field":
			hasBody = true
			if attached == "" && i+1 < len(args) {
				i++
				attached = args[i]
			}
			if strings.Contains(strings.ToLower(attached), "mutation") {
				hasMutation = true
			}
			if q, ok := strings.CutPrefix(attached, "query="); ok && reGraphQLRead.MatchString(q) {
				readsGraphQL = true
			}
		case "--input", "--form":
			hasBody = true
			opaque = true
		}
	}
	if method == "GET" || method == "HEAD" || (method == "" && !hasBody) {
		return ASTDecision{Allowed: true}
	}
	if endpoint == "/graphql" && !hasMutation && readsGraphQL && !opaque {
		return ASTDecision{Allowed: true}
	}
	return ASTDecision{
		Allowed:     false,
		Reason:      "mutating or opaque gh api call is disallowed in read-only orchestrator stages",
		BlockedNode: "gh api",
	}
}

func checkReadOnlyFind(args []string) ASTDecision {
	for _, a := range args {
		switch a {
		case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fls", "-fprint", "-fprint0", "-fprintf":
			return ASTDecision{Allowed: false, Reason: fmt.Sprintf("find %s is disallowed in read-only stages", a), BlockedNode: "find"}
		}
	}
	return ASTDecision{Allowed: true}
}

func checkReadOnlySed(args []string) ASTDecision {
	for _, a := range args {
		if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
			return ASTDecision{Allowed: false, Reason: "sed in-place editing is disallowed in read-only stages", BlockedNode: "sed"}
		}
	}
	return ASTDecision{Allowed: true}
}

func checkReadOnlySort(args []string) ASTDecision {
	for _, a := range args {
		if a == "-o" || strings.HasPrefix(a, "-o") || a == "--output" || strings.HasPrefix(a, "--output=") {
			return ASTDecision{Allowed: false, Reason: "sort output-to-file is disallowed in read-only stages", BlockedNode: "sort"}
		}
	}
	return ASTDecision{Allowed: true}
}

func staticWord(w *syntax.Word) (string, bool) {
	if w == nil {
		return "", false
	}
	var b strings.Builder
	for _, p := range w.Parts {
		switch part := p.(type) {
		case *syntax.Lit:
			b.WriteString(part.Value)
		case *syntax.SglQuoted:
			b.WriteString(part.Value)
		case *syntax.DblQuoted:
			for _, inner := range part.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return "", false
				}
				b.WriteString(lit.Value)
			}
		default:
			return "", false
		}
	}
	return b.String(), true
}

func positionalOperands(args []string) []string {
	return positionalOperandsWithValued(args)
}

func positionalOperandsWithValued(args []string, valuedFlags ...string) []string {
	var ops []string
	afterDoubleDash := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !afterDoubleDash && a == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash && strings.HasPrefix(a, "-") {
			if slices.Contains(valuedFlags, a) && i+1 < len(args) {
				i++
			}
			continue
		}
		ops = append(ops, a)
	}
	return ops
}

func hasAnyFlag(args []string, flags ...string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if slices.Contains(flags, a) {
			return true
		}
	}
	return false
}

func isDangerousEnvOverride(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	switch upper {
	case "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "GIT_SSH_COMMAND",
		"GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT", "GIT_ASKPASS", "PATH":
		return true
	default:
		return false
	}
}
