// Package maintenance implements NeoWarp bot background governance: read-only
// Look-Around syntax and command allowlists, Nightly Memory Tidy-Up and
// zero-LLM owner-decision Salvage, Automatic Skill Proposal review queues,
// awake-only power/sleep gating, NO_REPLY quiet-turn detection, and the
// cross-bot Chief of Staff Needs-you aggregator and digest builder.
package maintenance

import (
	"fmt"
	"regexp"
	"strings"
)

// LookAroundShell identifies the shell grammar used to evaluate a read-only command.
type LookAroundShell string

const (
	ShellBash       LookAroundShell = "bash"
	ShellPowerShell LookAroundShell = "powershell"
)

// ReadOnlySessionMode distinguishes look-around (read allowlist) from reply-only
// (tool-free runs such as Nightly Tidy-Up).
type ReadOnlySessionMode string

const (
	ModeLookAround ReadOnlySessionMode = "look-around"
	ModeReplyOnly  ReadOnlySessionMode = "reply-only"
)

const (
	// LookAroundRefusal is the canonical refusal message for disallowed Look-Around actions.
	LookAroundRefusal = "Looking around can only read. Suggest this as a next step instead."
	// ReplyOnlyRefusal is the canonical refusal message for any tool call in a reply-only run.
	ReplyOnlyRefusal = "A tidy-up only replies: everything it needs is in its prompt."
)

// LookAroundDisallowedTools lists CLI tools never offered to a Look-Around run.
var LookAroundDisallowedTools = []string{
	"Write",
	"Edit",
	"MultiEdit",
	"NotebookEdit",
	"WebFetch",
	"WebSearch",
	"Task",
	"Agent",
}

// ReadOrchestrationMethods lists the read-only orchestration RPC methods allowed
// during a Look-Around run.
var ReadOrchestrationMethods = map[string]struct{}{
	"orchestration.runList":        {},
	"orchestration.runShow":        {},
	"orchestration.runCurrent":     {},
	"orchestration.taskList":       {},
	"orchestration.workerList":     {},
	"orchestration.workerShow":     {},
	"orchestration.dispatchShow":   {},
	"orchestration.brief":          {},
	"orchestration.gateList":       {},
	"orchestration.callerShow":     {},
	"orchestration.sessionAddress": {},
	"orchestration.partyLocation":  {},
	"orchestration.check":          {},
}

// LookAroundToolDecision reports whether a Look-Around tool or command call is allowed.
type LookAroundToolDecision struct {
	Allowed  bool
	Decision string
	Reason   string
}

type shellWord struct {
	text   string
	quoted bool
}

var (
	rePlainWord         = regexp.MustCompile(`^[A-Za-z0-9._/:=@,+-]+$`)
	reCurlyQuoteOrDash  = regexp.MustCompile(`[\x{2013}-\x{201E}]`)
	reInvisibleChar     = regexp.MustCompile(`[\x00-\x08\x0B\x0C\x0E-\x1F\x7F\x{0085}\x{2028}\x{2029}\x{FEFF}]`)
	reTrailingBashRedir = regexp.MustCompile(`[ \t]+2>(?:&1|/dev/null)$`)
	reTrailingPSRedir   = regexp.MustCompile(`[ \t]+2>&1$`)
	reSubcommandWord    = regexp.MustCompile(`^[a-z][a-z-]*$`)
	reGitHubRepo        = regexp.MustCompile(`^(?:github\.com/)?[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
	reGitHubURL         = regexp.MustCompile(`^https://github\.com/`)
	reNeoWarpRefusedArg = regexp.MustCompile(`^--(join|download|out|offer)`)
	reGHRefusedLong     = regexp.MustCompile(`^--(method|input|field|raw-field)`)
	reGHRefusedShort    = regexp.MustCompile(`^-[^-]*[XfF]`)
	reGHRefusedRWShort  = regexp.MustCompile(`^-[^-]*[Rw]`)
	reGitRefusedLong    = regexp.MustCompile(`^--(output|exec|ext-diff|textconv|upload-pack|receive-pack)`)
	reGitRefusedShortO  = regexp.MustCompile(`^-[^-]*o`)
	reSelectorFlag      = regexp.MustCompile(`--(?:pairing-code|environment)(?:[^A-Za-z0-9-]|$)`)
	reSystemPowerShell  = regexp.MustCompile(
		`^[a-z]:\\(?:windows\\system32\\windowspowershell\\v1\.0\\powershell|program files\\powershell\\\d+(?:-preview)?\\pwsh)\.exe$`,
	)
	rePosixShellPrefix = regexp.MustCompile(
		`^(?:(?:/usr|/usr/local|/opt/homebrew)?/bin/)?(?:ba|z)?sh[ \t]+-l?c[ \t]+(.*)$`,
	)
	rePipeRedirect    = regexp.MustCompile(`\d*(?:>>?|<)(?:&\d*-?)?`)
	reExpansionSyntax = regexp.MustCompile(`\$\(?|` + "`")
)

var cliGlobalValueFlags = []string{"pairing-code", "environment"}

var cliBooleanFlags = map[string]struct{}{
	"accept-changed-state": {}, "activate": {}, "agent-wait": {}, "all": {},
	"allow-failed-archive-hook": {}, "allow-public": {}, "allow-system-shortcut": {},
	"annotate": {}, "attachments": {}, "check": {}, "children": {}, "comments": {},
	"compact": {}, "connect": {}, "current": {}, "current-json": {}, "current-sqlite": {},
	"debug": {}, "delete-branch": {}, "delta": {}, "dry-run": {}, "enter": {}, "focus": {},
	"force": {}, "fresh": {}, "full": {}, "full-tree": {}, "grant-desktop-control": {},
	"help": {}, "if-changed": {}, "include-archived": {}, "include-remote": {},
	"include-visual-layouts": {}, "index-status": {}, "inject": {}, "interactive": {},
	"interrupt": {}, "join": {}, "json": {}, "keep-open": {}, "latest-json": {}, "local": {},
	"me": {}, "messages": {}, "mobile": {}, "mobile-pairing": {}, "new-window": {},
	"no-pairing": {}, "no-screenshot": {}, "parent-current": {}, "provision": {}, "ready": {},
	"recipe-json": {}, "reclaim-stale-lock": {}, "references": {}, "refuse-public": {},
	"reinstall": {}, "relations": {}, "relay": {}, "remove": {}, "removed": {},
	"restore-window": {}, "return-preamble": {}, "rotate": {}, "run-hooks": {}, "run-setup": {},
	"screen": {}, "show-profile": {}, "staged": {}, "supervise": {}, "switch": {}, "tab": {},
	"takeover-legacy": {}, "tasks": {}, "text-stdin": {}, "unread": {}, "urls": {},
	"value-stdin": {}, "wait": {}, "yes": {},
}

var lookAroundReadTools = map[string]struct{}{
	"Read": {}, "Grep": {}, "Glob": {}, "LS": {}, "TodoWrite": {}, "ToolSearch": {},
}

var lookAroundReadCommands = map[string][][]string{
	"neowarpd": {
		{"slack", "find"},
		{"slack", "read"},
		{"slack", "check"},
		{"bot", "connectors"},
		{"bot", "list"},
		{"bot", "chats"},
		{"bot", "item", "list"},
		{"bot", "item", "show"},
		{"bot", "work", "list"},
		{"linear", "issue"},
		{"linear", "search"},
		{"linear", "list-issues"},
		{"bot", "suggest"},
		{"automations", "list"},
		{"automations", "show"},
		{"repo", "list"},
		{"worktree", "ps"},
		{"worktree", "list"},
	},
	"gh": {
		{"pr", "view"},
		{"pr", "list"},
		{"pr", "checks"},
		{"pr", "diff"},
		{"issue", "view"},
		{"issue", "list"},
		{"run", "view"},
		{"run", "list"},
	},
	"git": {
		{"log"},
		{"show"},
		{"diff"},
		{"status"},
		{"branch"},
		{"rev-parse"},
		{"ls-files"},
	},
}

var gitBranchListingFlags = map[string]struct{}{
	"-a": {}, "-r": {}, "--all": {}, "--remotes": {},
}

// ToolFreeSession reports whether mode disallows every tool call unconditionally.
func ToolFreeSession(mode ReadOnlySessionMode) bool {
	return mode == ModeReplyOnly
}

// TrimBlanks removes only leading and trailing ASCII spaces and tabs, keeping
// newlines and BOMs intact for character and syntax checks.
func TrimBlanks(text string) string {
	return strings.Trim(text, " \t")
}

// CharacterRefusal returns a refusal reason when command contains control,
// invisible, or PowerShell curly quote/en-dash characters (U+2013..U+201E).
func CharacterRefusal(command string) string {
	if reInvisibleChar.MatchString(command) {
		return syntaxRefusal("a control or invisible character")
	}
	if match := reCurlyQuoteOrDash.FindString(command); match != "" {
		return syntaxRefusal(fmt.Sprintf(`a curly quote or dash ("%s"; use straight ' and -)`, match))
	}
	return ""
}

// UnwrapShell extracts the inner command from a POSIX shell wrapper such as
// `/bin/zsh -lc '<cmd>'` or `bash -c '<cmd>'`, returning trimmed text otherwise.
func UnwrapShell(command string) string {
	trimmed := TrimBlanks(command)
	m := rePosixShellPrefix.FindStringSubmatch(trimmed)
	if len(m) != 2 {
		return trimmed
	}
	if unwrapped, ok := parseShlexWord(m[1]); ok {
		return unwrapped
	}
	return trimmed
}

// UnwrapCodexPowerShell extracts the inner script from a Codex Windows PowerShell
// launcher (`<system powershell/pwsh> -NoProfile [-NonInteractive] -Command <script>`).
func UnwrapCodexPowerShell(command string) (string, bool) {
	trimmed := TrimBlanks(command)
	exe, rest, ok := consumeShlexWord(trimmed)
	if !ok || !reSystemPowerShell.MatchString(strings.ToLower(exe)) {
		return "", false
	}
	rest, ok = consumeBlankPrefix(rest)
	if !ok {
		return "", false
	}
	flag1, rest, ok := consumePlainFlag(rest)
	if !ok || !strings.EqualFold(flag1, "-NoProfile") {
		return "", false
	}
	rest, ok = consumeBlankPrefix(rest)
	if !ok {
		return "", false
	}
	nextFlag, afterNext, ok := consumePlainFlag(rest)
	if !ok {
		return "", false
	}
	if strings.EqualFold(nextFlag, "-NonInteractive") {
		rest, ok = consumeBlankPrefix(afterNext)
		if !ok {
			return "", false
		}
		nextFlag, afterNext, ok = consumePlainFlag(rest)
		if !ok {
			return "", false
		}
	}
	if !strings.EqualFold(nextFlag, "-Command") {
		return "", false
	}
	scriptPart, ok := consumeBlankPrefix(afterNext)
	if !ok {
		return "", false
	}
	script, ok := parseShlexWord(scriptPart)
	if !ok {
		return "", false
	}
	return script, true
}

// CodexCommandShells returns the shell grammars a Codex command must satisfy on goos.
// On Windows, commands may run in PowerShell or Bash (Git Bash/WSL) and must pass both.
func CodexCommandShells(goos string) []LookAroundShell {
	if goos == "windows" {
		return []LookAroundShell{ShellPowerShell, ShellBash}
	}
	return []LookAroundShell{ShellBash}
}

// LookAroundCommandRefusal evaluates command against shell read-only rules and
// returns an empty string when allowed or a human-readable refusal reason otherwise.
func LookAroundCommandRefusal(command string, shell LookAroundShell, isWindows bool) string {
	unwrapped := TrimBlanks(command)
	if shell == ShellBash {
		unwrapped = UnwrapShell(command)
	} else if inner, ok := UnwrapCodexPowerShell(command); ok {
		unwrapped = inner
	}
	if reason := CharacterRefusal(unwrapped); reason != "" {
		return reason
	}
	parts := chainParts(unwrapped)
	for _, part := range parts {
		if refusal := partRefusal(part, shell, isWindows); refusal != "" {
			if sel := matchSelectorFlag(part); sel != "" {
				return notARead(fmt.Sprintf(`"%s" makes this more than a read of this NeoWarp`, sel))
			}
			if len(parts) > 1 {
				shown := part
				if shown == "" {
					shown = "(empty)"
				}
				return fmt.Sprintf("%s Refused part: %s", refusal, shown)
			}
			return refusal
		}
	}
	return ""
}

// LookAroundCommandAllowed reports whether command is permitted under shell.
func LookAroundCommandAllowed(command string, shell LookAroundShell, isWindows bool) bool {
	return LookAroundCommandRefusal(command, shell, isWindows) == ""
}

// LookAroundShellDecision checks command against every shell in shells.
func LookAroundShellDecision(command string, shells []LookAroundShell, isWindows bool) LookAroundToolDecision {
	if strings.TrimSpace(command) == "" {
		return denyDecision(notARead("the command is missing"))
	}
	for _, shell := range shells {
		if refusal := LookAroundCommandRefusal(command, shell, isWindows); refusal != "" {
			return denyDecision(refusal)
		}
	}
	return allowDecision()
}

// LookAroundCodexCommandDecision validates a Codex command on goos, unwrapping
// trusted Windows PowerShell wrappers before enforcing both PowerShell and Bash rules.
func LookAroundCodexCommandDecision(command, goos string) LookAroundToolDecision {
	isWin := goos == "windows"
	effective := command
	if isWin {
		if inner, ok := UnwrapCodexPowerShell(command); ok {
			effective = inner
		}
	}
	return LookAroundShellDecision(effective, CodexCommandShells(goos), isWin)
}

// LookAroundToolCallDecision decides whether toolName with optional shell command
// is allowed during a Look-Around run.
func LookAroundToolCallDecision(toolName, command string, isWindows bool) LookAroundToolDecision {
	if _, ok := lookAroundReadTools[toolName]; ok {
		return allowDecision()
	}
	switch toolName {
	case "Bash":
		return LookAroundShellDecision(command, []LookAroundShell{ShellBash}, isWindows)
	case "PowerShell":
		return LookAroundShellDecision(command, []LookAroundShell{ShellPowerShell}, true)
	default:
		return denyDecision(fmt.Sprintf(
			"Looking around can only read: the %s tool isn't allowed. "+
				"Reads run through Read, Grep, Glob, Bash or PowerShell; suggest anything else as a next step instead.",
			toolName,
		))
	}
}

// LookAroundConnectorVerbAllowed reports whether a connector read verb is permitted
// during Look-Around (blocking channel join and file download mutations).
func LookAroundConnectorVerbAllowed(verb string, join, hasDownload bool) bool {
	switch verb {
	case "check":
		return !join
	case "read":
		return !hasDownload
	case "find", "capabilities", "places":
		return true
	default:
		return false
	}
}

// LookAroundOrchestrationAllowed reports whether an orchestration RPC method is read-only.
func LookAroundOrchestrationAllowed(method string) bool {
	_, ok := ReadOrchestrationMethods[method]
	return ok
}

func allowDecision() LookAroundToolDecision {
	return LookAroundToolDecision{Allowed: true, Decision: "allow"}
}

func denyDecision(reason string) LookAroundToolDecision {
	return LookAroundToolDecision{Allowed: false, Decision: "deny", Reason: reason}
}

func notARead(what string) string {
	return fmt.Sprintf("Looking around can only read: %s. Suggest this as a next step instead.", what)
}

func syntaxRefusal(what string) string {
	return fmt.Sprintf(
		"Looking around runs plain reads, chained only with ;, && or || and ending at most in 2>&1: "+
			"%s isn't allowed. Use plain words or 'single quotes'.",
		what,
	)
}

func partRefusal(part string, shell LookAroundShell, isWindows bool) string {
	read := stripTrailingRedirect(part, shell)
	inner := normalizeBotCLIPrefix(read, shell)
	parsed, ok := parseShellWords(inner)
	if !ok {
		return shellSyntaxRefusal(inner)
	}
	if shell == ShellPowerShell {
		if refusal := powerShellWordRefusal(parsed); refusal != "" {
			return refusal
		}
	}
	if shell == ShellPowerShell || isWindows {
		if refusal := windowsLauncherWordRefusal(parsed); refusal != "" {
			return refusal
		}
	}
	if len(parsed) == 0 {
		return notARead("an empty command runs nothing")
	}
	program := parsed[0].text
	rest := make([]string, len(parsed)-1)
	for i := 1; i < len(parsed); i++ {
		rest[i-1] = parsed[i].text
	}
	allowedPaths, exists := lookAroundReadCommands[program]
	if !exists {
		return notARead(fmt.Sprintf(`"%s" isn't a read`, summarizeSubcommand(program, rest)))
	}
	matchedPath := matchCommandPath(allowedPaths, rest)
	if matchedPath == nil {
		return notARead(fmt.Sprintf(`"%s" isn't a read`, summarizeSubcommand(program, rest)))
	}
	name := program + " " + strings.Join(matchedPath, " ")
	args := rest[len(matchedPath):]
	for _, arg := range args {
		if isRefusedArg(program, arg) {
			label := arg
			if strings.HasPrefix(arg, "--") {
				if eq := strings.IndexByte(arg, '='); eq >= 0 {
					label = arg[:eq]
				}
			}
			return notARead(fmt.Sprintf(`"%s" makes "%s" more than a read`, label, name))
		}
	}
	if name == "neowarpd bot chats" {
		for _, pos := range cliPositionalWords(args) {
			if pos == "open" {
				return notARead(`"neowarpd bot chats open" changes which tabs are open`)
			}
		}
	}
	if program == "gh" && !ghStaysOnGitHub(args) {
		return notARead(fmt.Sprintf(`"%s" may only read github.com, without --web`, name))
	}
	if matchedPath[0] == "branch" {
		for _, arg := range args {
			if _, ok := gitBranchListingFlags[arg]; !ok {
				return notARead(`"git branch" may only list branches`)
			}
		}
	}
	return ""
}

func stripTrailingRedirect(part string, shell LookAroundShell) string {
	if shell == ShellPowerShell {
		return reTrailingPSRedir.ReplaceAllString(part, "")
	}
	return reTrailingBashRedir.ReplaceAllString(part, "")
}

func normalizeBotCLIPrefix(cmd string, shell LookAroundShell) string {
	if shell != ShellBash {
		return cmd
	}
	for _, prefix := range []string{`"$NEOWARP_BOT_CLI" `, `$NEOWARP_BOT_CLI `} {
		if strings.HasPrefix(cmd, prefix) {
			return "neowarpd " + cmd[len(prefix):]
		}
	}
	return cmd
}

func matchCommandPath(paths [][]string, rest []string) []string {
	for _, cand := range paths {
		if len(rest) < len(cand) {
			continue
		}
		match := true
		for i, w := range cand {
			if rest[i] != w {
				match = false
				break
			}
		}
		if match {
			return cand
		}
	}
	return nil
}

func summarizeSubcommand(program string, rest []string) string {
	limit := 3
	for i, w := range rest {
		if !reSubcommandWord.MatchString(w) {
			limit = i
			break
		}
	}
	if limit > len(rest) {
		limit = len(rest)
	}
	if limit > 3 {
		limit = 3
	}
	if limit == 0 {
		return program
	}
	return program + " " + strings.Join(rest[:limit], " ")
}

func isRefusedArg(program, word string) bool {
	switch program {
	case "neowarpd":
		if reNeoWarpRefusedArg.MatchString(word) {
			return true
		}
		for _, flag := range cliGlobalValueFlags {
			if word == "--"+flag || strings.HasPrefix(word, "--"+flag+"=") {
				return true
			}
		}
		return false
	case "gh":
		return reGHRefusedLong.MatchString(word) || reGHRefusedShort.MatchString(word)
	case "git":
		return strings.HasPrefix(word, "-c") ||
			reGitRefusedShortO.MatchString(word) ||
			reGitRefusedLong.MatchString(word) ||
			strings.HasPrefix(word, ":")
	default:
		return false
	}
}

func ghStaysOnGitHub(args []string) bool {
	for i, word := range args {
		if word == "-R" || word == "--repo" {
			if i+1 >= len(args) {
				return false
			}
			continue
		}
		if i > 0 && (args[i-1] == "-R" || args[i-1] == "--repo") {
			if !reGitHubRepo.MatchString(word) {
				return false
			}
			continue
		}
		if strings.HasPrefix(word, "--repo=") {
			if !reGitHubRepo.MatchString(strings.TrimPrefix(word, "--repo=")) {
				return false
			}
			continue
		}
		if word == "--web" || strings.HasPrefix(word, "--web=") || (reGHRefusedRWShort.MatchString(word) && word != "-R") {
			return false
		}
		if strings.Contains(word, "://") && !reGitHubURL.MatchString(word) {
			return false
		}
	}
	return true
}

func cliPositionalWords(args []string) []string {
	var pos []string
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(w, "--") {
			pos = append(pos, w)
			continue
		}
		if strings.Contains(w, "=") {
			continue
		}
		if _, isBool := cliBooleanFlags[w[2:]]; !isBool && i+1 < len(args) && !strings.HasPrefix(args[i+1], "--") {
			i++
		}
	}
	return pos
}

func matchSelectorFlag(part string) string {
	loc := reSelectorFlag.FindString(part)
	if loc == "" {
		return ""
	}
	for _, flag := range cliGlobalValueFlags {
		full := "--" + flag
		if strings.HasPrefix(loc, full) {
			return full
		}
	}
	return ""
}

func chainParts(command string) []string {
	var parts []string
	start := 0
	quoted := false
	for i := 0; i < len(command); i++ {
		ch := command[i]
		if ch == '\'' {
			quoted = !quoted
			continue
		}
		if quoted {
			continue
		}
		if ch == ';' {
			parts = append(parts, TrimBlanks(command[start:i]))
			start = i + 1
		} else if (ch == '&' || ch == '|') && i+1 < len(command) && command[i+1] == ch {
			parts = append(parts, TrimBlanks(command[start:i]))
			i++
			start = i + 1
		}
	}
	parts = append(parts, TrimBlanks(command[start:]))
	return parts
}

func parseShellWords(command string) ([]shellWord, bool) {
	var out []shellWord
	i := 0
	n := len(command)
	for i < n {
		for i < n && (command[i] == ' ' || command[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		if command[i] == '\'' {
			end := i + 1
			for end < n && command[end] != '\'' {
				if command[end] == '\n' || command[end] == '\r' {
					return nil, false
				}
				end++
			}
			if end >= n {
				return nil, false
			}
			if end+1 < n && command[end+1] != ' ' && command[end+1] != '\t' {
				return nil, false
			}
			out = append(out, shellWord{text: command[i+1 : end], quoted: true})
			i = end + 1
			continue
		}
		end := i
		for end < n && command[end] != ' ' && command[end] != '\t' {
			if command[end] == '\'' || command[end] == '\n' || command[end] == '\r' {
				return nil, false
			}
			end++
		}
		plain := command[i:end]
		if !rePlainWord.MatchString(plain) || strings.HasPrefix(plain, "=") {
			return nil, false
		}
		out = append(out, shellWord{text: plain, quoted: false})
		i = end
	}
	return out, true
}

func shellSyntaxRefusal(command string) string {
	unquoted := blankSingleQuoted(command)
	if strings.ContainsAny(unquoted, "\n\r") {
		return syntaxRefusal("a second line")
	}
	if strings.ContainsRune(unquoted, '"') {
		return syntaxRefusal("double quotes (use 'single quotes')")
	}
	if strings.ContainsRune(unquoted, '|') {
		return syntaxRefusal(`a pipe ("|")`)
	}
	if match := rePipeRedirect.FindString(unquoted); match != "" {
		return syntaxRefusal(fmt.Sprintf(`a redirect ("%s")`, match))
	}
	if strings.ContainsRune(unquoted, '&') {
		return syntaxRefusal(`running in the background ("&")`)
	}
	if match := reExpansionSyntax.FindString(unquoted); match != "" {
		return syntaxRefusal(fmt.Sprintf(`expansion ("%s")`, match))
	}
	for _, token := range strings.FieldsFunc(unquoted, func(r rune) bool { return r == ' ' || r == '\t' }) {
		if token != "" && !rePlainWord.MatchString(token) {
			return syntaxRefusal(fmt.Sprintf(`"%s"`, token))
		}
	}
	return syntaxRefusal(fmt.Sprintf(`"%s"`, command))
}

func blankSingleQuoted(command string) string {
	var b strings.Builder
	b.Grow(len(command))
	for i := 0; i < len(command); i++ {
		if command[i] != '\'' {
			b.WriteByte(command[i])
			continue
		}
		end := i + 1
		closed := false
		for end < len(command) {
			if command[end] == '\n' || command[end] == '\r' {
				break
			}
			if command[end] == '\'' {
				closed = true
				break
			}
			end++
		}
		if closed {
			b.WriteString("''")
			i = end
		} else {
			b.WriteByte(command[i])
		}
	}
	return b.String()
}

func powerShellWordRefusal(parts []shellWord) string {
	for _, w := range parts {
		if w.quoted && strings.ContainsRune(w.text, '"') {
			return syntaxRefusal("a double quote inside 'single quotes' in PowerShell")
		}
		if w.quoted && (w.text == "" || strings.HasSuffix(w.text, `\`)) {
			return syntaxRefusal(fmt.Sprintf(`'%s' (empty or ending in \) in PowerShell`, w.text))
		}
		if !w.quoted && strings.HasPrefix(w.text, "@") {
			return syntaxRefusal(fmt.Sprintf(`"%s" (splatting in PowerShell)`, w.text))
		}
		if !w.quoted && strings.ContainsRune(w.text, ',') {
			return syntaxRefusal(fmt.Sprintf(
				`"%s" (an array in PowerShell; repeat the flag per value, as in --json a --json b)`,
				w.text,
			))
		}
	}
	return ""
}

func windowsLauncherWordRefusal(parts []shellWord) string {
	for _, w := range parts {
		if w.quoted && strings.ContainsAny(w.text, "&|<>^%!") {
			return syntaxRefusal(fmt.Sprintf(`'%s' (cmd.exe reads & | < > ^ %% ! even in quotes on Windows)`, w.text))
		}
		if w.quoted && strings.ContainsAny(w.text, ",;") && !strings.ContainsAny(w.text, " \t") {
			return syntaxRefusal(fmt.Sprintf(
				`'%s' (cmd.exe splits a value at , or ; when it has no space; repeat the flag per value, as in --json a --json b)`,
				w.text,
			))
		}
	}
	return ""
}

func parseShlexWord(s string) (string, bool) {
	val, rest, ok := consumeShlexWord(s)
	return val, ok && rest == ""
}

func consumeShlexWord(s string) (string, string, bool) {
	if s == "" {
		return "", "", false
	}
	var out strings.Builder
	i := 0
	consumed := false
	prevSingle := false
	for i < len(s) {
		ch := s[i]
		if ch == ' ' || ch == '\t' {
			break
		}
		switch ch {
		case '\'':
			if prevSingle {
				return "", "", false
			}
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return "", "", false
			}
			out.WriteString(s[i+1 : i+1+end])
			i += end + 2
			consumed = true
			prevSingle = true
		case '"':
			prevSingle = false
			i++
			closed := false
			for i < len(s) {
				c := s[i]
				if c == '"' {
					i++
					closed = true
					break
				}
				if c == '$' || c == '`' || c == '!' {
					return "", "", false
				}
				if c == '\\' {
					if i+1 >= len(s) || (s[i+1] != '"' && s[i+1] != '\\') {
						return "", "", false
					}
					out.WriteByte(s[i+1])
					i += 2
					continue
				}
				out.WriteByte(c)
				i++
			}
			if !closed {
				return "", "", false
			}
			consumed = true
		case '\\':
			prevSingle = false
			if i+1 >= len(s) || s[i+1] != '\'' {
				return "", "", false
			}
			out.WriteByte('\'')
			i += 2
			consumed = true
		default:
			if !consumed {
				end := i
				for end < len(s) && s[end] != ' ' && s[end] != '\t' {
					if !rePlainWord.MatchString(s[end:end+1]) && s[end] != '\\' {
						return "", "", false
					}
					end++
				}
				out.WriteString(s[i:end])
				return out.String(), s[end:], end > i
			}
			return "", "", false
		}
	}
	if !consumed {
		return "", "", false
	}
	return out.String(), s[i:], true
}

func consumeBlankPrefix(s string) (string, bool) {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}
	return s[i:], i > 0
}

func consumePlainFlag(s string) (string, string, bool) {
	end := 0
	for end < len(s) && s[end] != ' ' && s[end] != '\t' {
		end++
	}
	if end == 0 {
		return "", "", false
	}
	return s[:end], s[end:], true
}
