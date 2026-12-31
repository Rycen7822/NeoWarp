package handoff

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Handoff note framing, hard size budgets, and redaction placeholders.
const (
	Prefix              = "<factory-handoff-request"
	ClosingTag          = "</factory-handoff-request>"
	DefaultMaxChars     = 32_000
	MaxBytes            = 96 * 1024
	HomePlaceholder     = "<HOME>"
	RedactedPlaceholder = "[REDACTED]"
)

// Handoff reason constants for stage transitions, model switches, and rotations.
const (
	ReasonStageTransition     = "stage_transition"
	ReasonModelSwitch         = "model_switch"
	ReasonFingerprintRotation = "fingerprint_rotation"
	ReasonFork                = "fork"
)

const (
	previousTurnLimit  = 5
	olderTurnLimit     = 15
	latestTurnBudget   = 10_000
	latestUserCap      = 3_000
	previousTurnBudget = 2_000
	previousUserCap    = 600
	olderTurnBudget    = 350
	olderUserCap       = 150
	unfinishedCap      = 4_000
	originalTaskCap    = 2_000
	changedFileLimit   = 50
	changedFileCap     = 160
	artifactLimit      = 50
	historyPathCap     = 400
	defaultTerminalCap = 6_000
	defaultInherited   = 18_000
	inheritedMin       = 500
	defaultDiffCap     = 2_400
	minDiffCap         = 240
	defaultFailureCap  = 2_400
	minFailureCap      = 320
	clipMarker         = "\n…[clipped]…\n"
	lineClipMarker     = " …[clipped]… "
)

var (
	handoffTagPattern     = regexp.MustCompile(`(?i)factory-handoff-request`)
	handoffHeadingPattern = regexp.MustCompile(`(?m)^([ \t]*)#`)
	pemPrivateKeyPattern  = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----.*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	tokenPatterns         = []*regexp.Regexp{
		regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bsk-(?:proj-|live-|test-)?[A-Za-z0-9_-]{16,}\b`),
		regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`),
		regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{20,}\b`),
		regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`),
		regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
		regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{35}\b`),
		regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{20,}\b`),
	}
	authHeaderPattern = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9._~+/=-]{8,}`)
	urlCredsPattern   = regexp.MustCompile(`(https?://)([^/\s:@]+:[^/\s@]+)@`)
	kvSecretPattern   = regexp.MustCompile(
		`(?i)(\b[A-Z0-9_]*(?:API_KEY|SECRET_KEY|ACCESS_TOKEN|AUTH_TOKEN|PRIVATE_KEY|CLIENT_SECRET|PASSWORD|PASSWD)\b\s*[:=]\s*["']?)` +
			`([^\s"'` + "`" + `,;]{8,})`,
	)
)

// Turn represents one chronological user/agent exchange in a session.
type Turn struct {
	UserRequest   string    `json:"user_request"`
	AgentResponse string    `json:"agent_response"`
	At            time.Time `json:"at,omitzero"`
	Harness       string    `json:"harness,omitempty"`
	StageKey      string    `json:"stage_key,omitempty"`
	Unfinished    bool      `json:"unfinished,omitempty"`
}

// Artifact identifies one file persisted in the session artifact directory.
type Artifact struct {
	Path      string    `json:"path"`
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// FileDiff carries a key workspace diff preserved across handoffs.
type FileDiff struct {
	Path    string `json:"path"`
	Summary string `json:"summary,omitempty"`
	Patch   string `json:"patch,omitempty"`
}

// CheckFailure captures an L1 check failure and bounded stderr tail.
type CheckFailure struct {
	CheckName  string `json:"check_name"`
	Command    string `json:"command,omitempty"`
	ExitCode   int    `json:"exit_code"`
	StderrTail string `json:"stderr_tail,omitempty"`
}

// ForkInfo identifies the source run and checkpoint when building a fork handoff.
type ForkInfo struct {
	SourceRunID        string `json:"source_run_id"`
	SourceCheckpointID string `json:"source_checkpoint_id,omitempty"`
	SourceTitle        string `json:"source_title,omitempty"`
}

// Request supplies all deterministic inputs for zero-LLM handoff rendering.
type Request struct {
	HandoffID           string         `json:"handoff_id,omitempty"`
	Reason              string         `json:"reason,omitempty"`
	RunID               string         `json:"run_id,omitempty"`
	FromStage           string         `json:"from_stage,omitempty"`
	ToStage             string         `json:"to_stage,omitempty"`
	SourceHarness       string         `json:"source_harness,omitempty"`
	TargetHarness       string         `json:"target_harness,omitempty"`
	SourceModel         string         `json:"source_model,omitempty"`
	TargetModel         string         `json:"target_model,omitempty"`
	PreviousFingerprint string         `json:"previous_fingerprint,omitempty"`
	NewFingerprint      string         `json:"new_fingerprint,omitempty"`
	SessionTitle        string         `json:"session_title,omitempty"`
	Project             string         `json:"project,omitempty"`
	WorkspacePath       string         `json:"workspace_path,omitempty"`
	Branch              string         `json:"branch,omitempty"`
	At                  time.Time      `json:"at,omitzero"`
	OriginalTask        string         `json:"original_task,omitempty"`
	ChangedFiles        []string       `json:"changed_files,omitempty"`
	KeyDiffs            []FileDiff     `json:"key_diffs,omitempty"`
	L1Failures          []CheckFailure `json:"l1_failures,omitempty"`
	ArtifactDir         string         `json:"artifact_dir,omitempty"`
	Artifacts           []Artifact     `json:"artifacts,omitempty"`
	Turns               []Turn         `json:"turns,omitempty"`
	UnfinishedRequest   string         `json:"unfinished_request,omitempty"`
	Inherited           string         `json:"inherited,omitempty"`
	TerminalOutput      string         `json:"terminal_output,omitempty"`
	FullHistoryHint     string         `json:"full_history_hint,omitempty"`
	Fork                *ForkInfo      `json:"fork,omitempty"`
	HomeDir             string         `json:"home_dir,omitempty"`
	ExtraSecrets        []string       `json:"extra_secrets,omitempty"`
	MaxChars            int            `json:"max_chars,omitempty"`
	MaxBytes            int            `json:"max_bytes,omitempty"`
}

func (r Request) maxChars() int {
	if r.MaxChars > 0 && r.MaxChars < DefaultMaxChars {
		return r.MaxChars
	}
	return DefaultMaxChars
}

func (r Request) maxBytes() int {
	if r.MaxBytes > 0 && r.MaxBytes < MaxBytes {
		return r.MaxBytes
	}
	return MaxBytes
}

type renderBudget struct {
	older       []Turn
	recent      []Turn
	artifacts   int
	inherited   int
	terminalCap int
	diffCap     int
	failureCap  int
}

// Build deterministically renders a zero-LLM handoff note within 32,000 chars and 96 KiB.
func Build(req Request) string {
	recentStart := max(0, len(req.Turns)-1-previousTurnLimit)
	olderStart := max(0, recentStart-olderTurnLimit)

	b := renderBudget{
		recent:      req.Turns[recentStart:],
		older:       req.Turns[olderStart:recentStart],
		artifacts:   min(len(req.Artifacts), artifactLimit),
		inherited:   defaultInherited,
		terminalCap: defaultTerminalCap,
		diffCap:     defaultDiffCap,
		failureCap:  defaultFailureCap,
	}
	if strings.TrimSpace(req.Inherited) == "" {
		b.inherited = 0
	}
	if strings.TrimSpace(req.TerminalOutput) == "" {
		b.terminalCap = 0
	}
	if len(req.KeyDiffs) == 0 {
		b.diffCap = 0
	}
	if len(req.L1Failures) == 0 {
		b.failureCap = 0
	}

	maxChars, maxBytes := req.maxChars(), req.maxBytes()
	for {
		note := render(req, b)
		if fits(note, maxChars, maxBytes) {
			return note
		}
		switch {
		case b.inherited > 0:
			over := overflowRunes(note, maxChars, maxBytes)
			b.inherited -= over
			if b.inherited < inheritedMin {
				b.inherited = 0
			}
		case len(b.older) > 0:
			b.older = b.older[1:]
		case b.artifacts > 0:
			b.artifacts--
		case b.terminalCap > 0:
			if b.terminalCap > 1000 {
				b.terminalCap /= 2
			} else {
				b.terminalCap = 0
			}
		case len(b.recent) > 1:
			b.recent = b.recent[1:]
		case b.diffCap > minDiffCap:
			b.diffCap = max(minDiffCap, b.diffCap/2)
		case b.failureCap > minFailureCap:
			b.failureCap = max(minFailureCap, b.failureCap/2)
		default:
			return clipNotePreservingTag(note, maxChars, maxBytes)
		}
	}
}

// Redact removes HomeDir paths, explicit secret literals, and common credential patterns.
func Redact(text, homeDir string, extraSecrets ...string) string {
	out := replaceHome(text, homeDir)
	if len(extraSecrets) > 0 {
		sorted := make([]string, 0, len(extraSecrets))
		for _, s := range extraSecrets {
			if len(s) >= 4 {
				sorted = append(sorted, s)
			}
		}
		slices.SortFunc(sorted, func(a, b string) int {
			return len(b) - len(a)
		})
		for _, sec := range sorted {
			out = strings.ReplaceAll(out, sec, RedactedPlaceholder)
		}
	}
	out = pemPrivateKeyPattern.ReplaceAllString(out, RedactedPlaceholder)
	for _, pat := range tokenPatterns {
		out = pat.ReplaceAllString(out, RedactedPlaceholder)
	}
	out = authHeaderPattern.ReplaceAllString(out, "$1 "+RedactedPlaceholder)
	out = urlCredsPattern.ReplaceAllString(out, "${1}"+RedactedPlaceholder+"@")
	out = kvSecretPattern.ReplaceAllString(out, "${1}"+RedactedPlaceholder)
	return out
}

func render(req Request, bud renderBudget) string {
	var b strings.Builder
	attrs := make([]string, 0, 2)
	if id := strings.TrimSpace(req.HandoffID); id != "" {
		attrs = append(attrs, fmt.Sprintf("handoff-id=%q", id))
	}
	if reason := strings.TrimSpace(req.Reason); reason != "" {
		attrs = append(attrs, fmt.Sprintf("reason=%q", reason))
	}
	if len(attrs) > 0 {
		fmt.Fprintf(&b, "%s %s>\n", Prefix, strings.Join(attrs, " "))
	} else {
		b.WriteString(Prefix + ">\n")
	}

	writeIntro(&b, req)
	b.WriteString("- Workspace files and git state are authoritative; verify before relying on history.\n")
	b.WriteString("- Do not redo completed work.\n")

	b.WriteString("\n## Context\n")
	writeField(&b, "Run", req.RunID)
	writeField(&b, "Title", req.SessionTitle)
	writeField(&b, "Project", req.Project)
	writeField(&b, "Workspace", req.WorkspacePath)
	writeField(&b, "Git branch", req.Branch)
	if req.FromStage != "" || req.ToStage != "" {
		writeField(&b, "Stage transition", req.FromStage+" -> "+req.ToStage)
	}
	if req.SourceModel != "" || req.TargetModel != "" {
		writeField(&b, "Model transition", req.SourceModel+" -> "+req.TargetModel)
	}
	if req.PreviousFingerprint != "" || req.NewFingerprint != "" {
		writeField(&b, "Session fingerprint", req.PreviousFingerprint+" -> "+req.NewFingerprint)
	}
	if !req.At.IsZero() {
		writeField(&b, "Handed off at", req.At.UTC().Format(time.RFC3339))
	}

	if task := strings.TrimSpace(req.OriginalTask); task != "" && !taskShownInFull(task, bud.recent) {
		b.WriteString("\n## Original task\n")
		b.WriteString(quoteText(task, originalTaskCap, clipMarker))
		b.WriteByte('\n')
	}

	if len(req.L1Failures) > 0 {
		b.WriteString("\n## L1 verification failures\n")
		for _, f := range req.L1Failures {
			fmt.Fprintf(&b, "- Check `%s` (exit %d)", quoteLine(f.CheckName, 120), f.ExitCode)
			if cmd := strings.TrimSpace(f.Command); cmd != "" {
				fmt.Fprintf(&b, " cmd: `%s`", quoteLine(cmd, 180))
			}
			b.WriteByte('\n')
			if tail := strings.TrimSpace(f.StderrTail); tail != "" && bud.failureCap > 0 {
				b.WriteString(quoteText(tailText(tail, bud.failureCap), bud.failureCap+utf8.RuneCountInString(clipMarker), clipMarker))
				b.WriteByte('\n')
			}
		}
	}

	if len(req.ChangedFiles) > 0 {
		fmt.Fprintf(&b, "\n## Workspace state\nFiles changed (%d):\n", len(req.ChangedFiles))
		for i, name := range req.ChangedFiles {
			if i == changedFileLimit {
				fmt.Fprintf(&b, "(and %d more)\n", len(req.ChangedFiles)-changedFileLimit)
				break
			}
			fmt.Fprintf(&b, "- %s\n", quoteLine(name, changedFileCap))
		}
	}

	if len(req.KeyDiffs) > 0 {
		b.WriteString("\n## Key file diffs\n")
		for _, d := range req.KeyDiffs {
			fmt.Fprintf(&b, "- %s", quoteLine(d.Path, changedFileCap))
			if s := strings.TrimSpace(d.Summary); s != "" {
				fmt.Fprintf(&b, ": %s", quoteLine(s, 200))
			}
			b.WriteByte('\n')
			if patch := strings.TrimSpace(d.Patch); patch != "" && bud.diffCap > 0 {
				b.WriteString(quoteText(patch, bud.diffCap, clipMarker))
				b.WriteByte('\n')
			}
		}
	}

	if len(req.Artifacts) > 0 && bud.artifacts > 0 {
		fmt.Fprintf(&b, "\n## Artifacts\nDirectory `%s` (%d):\n", quoteLine(req.ArtifactDir, historyPathCap), len(req.Artifacts))
		for _, a := range req.Artifacts[:bud.artifacts] {
			fmt.Fprintf(&b, "- %s (%d bytes)\n", quoteLine(a.Path, changedFileCap), a.Size)
		}
		if hidden := len(req.Artifacts) - bud.artifacts; hidden > 0 {
			fmt.Fprintf(&b, "(%d more not listed)\n", hidden)
		}
	}

	if len(bud.older) > 0 {
		b.WriteString("\n## Older turns, oldest first\n")
		for _, t := range bud.older {
			u, a := budgetTurn(t, olderTurnBudget, olderUserCap, true)
			fmt.Fprintf(&b, "- User: %s\n  %s: %s\n", u, assistantLabel(t), a)
		}
	}
	if len(bud.recent) > 1 {
		b.WriteString("\n## Previous turns, oldest first\n")
		for _, t := range bud.recent[:len(bud.recent)-1] {
			u, a := budgetTurn(t, previousTurnBudget, previousUserCap, false)
			fmt.Fprintf(&b, "\nUser:\n%s\n%s:\n%s\n", u, assistantLabel(t), a)
		}
	}
	if len(bud.recent) > 0 {
		latest := bud.recent[len(bud.recent)-1]
		u, a := budgetTurn(latest, latestTurnBudget, latestUserCap, false)
		fmt.Fprintf(&b, "\n## Latest turn\nUser:\n%s\n%s:\n%s\n", u, assistantLabel(latest), a)
	}

	if unfinished := strings.TrimSpace(req.UnfinishedRequest); unfinished != "" {
		fmt.Fprintf(&b, "\n## Unfinished request\nUser:\n%s\n", quoteText(unfinished, unfinishedCap, clipMarker))
	}

	if inherited := strings.TrimSpace(req.Inherited); inherited != "" && bud.inherited > 0 {
		b.WriteString("\n## Inherited conversation\n")
		b.WriteString(quoteText(inherited, bud.inherited, clipMarker))
		b.WriteByte('\n')
	}

	if out := strings.TrimSpace(req.TerminalOutput); out != "" && bud.terminalCap > 0 {
		b.WriteString("\n## Recent terminal output\n")
		b.WriteString(quoteText(tailText(out, bud.terminalCap), bud.terminalCap+utf8.RuneCountInString(clipMarker), clipMarker))
		b.WriteByte('\n')
	}

	omitted := len(req.Turns) - len(bud.older) - len(bud.recent)
	if omitted > 0 || strings.TrimSpace(req.FullHistoryHint) != "" {
		b.WriteString("\n## Earlier history\n")
		var parts []string
		if omitted > 0 {
			parts = append(parts, fmt.Sprintf("%d earlier turns are not shown.", omitted))
		}
		if hint := strings.TrimSpace(req.FullHistoryHint); hint != "" {
			parts = append(parts, hint)
		}
		b.WriteString(strings.Join(parts, " ") + "\n")
	}

	b.WriteByte('\n')
	b.WriteString(ClosingTag)
	return Redact(b.String(), req.HomeDir, req.ExtraSecrets...)
}

func writeIntro(b *strings.Builder, req Request) {
	target := harnessLabel(req.TargetHarness)
	source := harnessLabel(req.SourceHarness)
	switch {
	case req.Fork != nil:
		fmt.Fprintf(b, "You are %s continuing a forked factory run from %s (checkpoint %s).\n",
			target, req.Fork.SourceRunID, req.Fork.SourceCheckpointID)
	case req.Reason == ReasonStageTransition && req.ToStage != "":
		fmt.Fprintf(b, "You are %s entering stage %q from stage %q (previously %s).\n",
			target, req.ToStage, req.FromStage, source)
	case req.Reason == ReasonModelSwitch:
		fmt.Fprintf(b, "You are %s (%s) taking over from %s (%s) after a model switch.\n",
			target, req.TargetModel, source, req.SourceModel)
	case req.Reason == ReasonFingerprintRotation:
		fmt.Fprintf(b, "You are %s resuming after a session-fingerprint rotation from %s.\n",
			target, source)
	default:
		fmt.Fprintf(b, "You are %s taking over this factory session from %s.\n", target, source)
	}
}

func fits(note string, maxChars, maxBytes int) bool {
	return utf8.RuneCountInString(note) <= maxChars && len(note) <= maxBytes
}

func overflowRunes(note string, maxChars, maxBytes int) int {
	charOver := utf8.RuneCountInString(note) - maxChars
	byteOver := (len(note) - maxBytes + 3) / 4
	return max(charOver, byteOver, 1)
}

func clipNotePreservingTag(note string, maxChars, maxBytes int) string {
	suffix := "\n" + ClosingTag
	suffixRunes := utf8.RuneCountInString(suffix)
	suffixBytes := len(suffix)
	if maxChars <= suffixRunes || maxBytes <= suffixBytes {
		return clipRaw(note, maxChars, maxBytes)
	}
	body := strings.TrimSuffix(note, ClosingTag)
	limit := maxChars - suffixRunes
	for {
		clipped := clipText(body, limit, clipMarker) + suffix
		if fits(clipped, maxChars, maxBytes) {
			return clipped
		}
		over := max(1, (len(clipped)-maxBytes+3)/4)
		limit -= over
		if limit <= utf8.RuneCountInString(clipMarker)+2 {
			return clipRaw(note, maxChars, maxBytes)
		}
	}
}

func clipRaw(s string, maxChars, maxBytes int) string {
	runes := []rune(s)
	if len(runes) > maxChars {
		runes = runes[:maxChars]
	}
	out := string(runes)
	for len(out) > maxBytes && len(runes) > 0 {
		runes = runes[:len(runes)-1]
		out = string(runes)
	}
	return out
}

func replaceHome(s, home string) string {
	home = strings.TrimSpace(home)
	if home == "" {
		return s
	}
	candidates := homeVariants(home)
	out := s
	for _, cand := range candidates {
		out = replaceHomeVariant(out, cand.value, cand.caseInsensitive)
	}
	return out
}

type homeVariant struct {
	value           string
	caseInsensitive bool
}

func homeVariants(home string) []homeVariant {
	cleaned := strings.TrimRight(home, `/\`)
	if cleaned == "" {
		return nil
	}
	isWinDrive := len(cleaned) >= 2 && cleaned[1] == ':' &&
		((cleaned[0] >= 'a' && cleaned[0] <= 'z') || (cleaned[0] >= 'A' && cleaned[0] <= 'Z'))
	if !strings.HasPrefix(cleaned, "/") && !isWinDrive {
		return nil
	}
	var variants []homeVariant
	if isWinDrive {
		back := strings.ReplaceAll(cleaned, "/", `\`)
		slash := strings.ReplaceAll(cleaned, `\`, "/")
		variants = append(variants, homeVariant{value: back, caseInsensitive: true})
		if slash != back {
			variants = append(variants, homeVariant{value: slash, caseInsensitive: true})
		}
		return variants
	}
	variants = append(variants, homeVariant{value: cleaned, caseInsensitive: false})
	return variants
}

func replaceHomeVariant(s, needle string, foldASCII bool) string {
	if needle == "" || len(s) < len(needle) {
		return s
	}
	searchSrc := s
	searchNeedle := needle
	if foldASCII {
		searchSrc = strings.ToLower(s)
		searchNeedle = strings.ToLower(needle)
	}
	var b strings.Builder
	pos := 0
	for {
		idx := strings.Index(searchSrc[pos:], searchNeedle)
		if idx < 0 {
			b.WriteString(s[pos:])
			return b.String()
		}
		start := pos + idx
		end := start + len(needle)
		b.WriteString(s[pos:start])
		leftOK := start == 0 || !isPathWordByte(s[start-1])
		rightOK := end == len(s) || !isPathWordByte(s[end])
		if leftOK && rightOK {
			b.WriteString(HomePlaceholder)
		} else {
			b.WriteString(s[start:end])
		}
		pos = end
	}
}

func isPathWordByte(c byte) bool {
	return c == '-' || c == '_' || c == '.' ||
		(c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func taskShownInFull(task string, recent []Turn) bool {
	for i, turn := range recent {
		limit := previousUserCap
		if i == len(recent)-1 {
			limit = latestUserCap
		}
		if strings.TrimSpace(turn.UserRequest) == task && utf8.RuneCountInString(task) <= limit {
			return true
		}
	}
	return false
}

func assistantLabel(t Turn) string {
	var notes []string
	if h := strings.TrimSpace(t.Harness); h != "" {
		notes = append(notes, h)
	}
	if s := strings.TrimSpace(t.StageKey); s != "" {
		notes = append(notes, "stage:"+s)
	}
	if t.Unfinished {
		notes = append(notes, "unfinished")
	}
	if len(notes) == 0 {
		return "Assistant"
	}
	return "Assistant (" + strings.Join(notes, ", ") + ")"
}

func harnessLabel(h string) string {
	if strings.TrimSpace(h) == "" {
		return "another agent"
	}
	return h
}

func writeField(b *strings.Builder, label, value string) {
	if value = strings.TrimSpace(value); value != "" {
		fmt.Fprintf(b, "%s: %s\n", label, quoteLine(value, changedFileCap))
	}
}

func budgetTurn(turn Turn, budget, userCap int, oneLine bool) (user, agent string) {
	marker := clipMarker
	uText, aText := strings.TrimSpace(turn.UserRequest), strings.TrimSpace(turn.AgentResponse)
	if oneLine {
		marker = lineClipMarker
		uText = strings.Join(strings.Fields(uText), " ")
		aText = strings.Join(strings.Fields(aText), " ")
	}
	user = quoteText(uText, userCap, marker)
	if aText == "" {
		if turn.Unfinished {
			return user, "(stopped before any response)"
		}
		return user, "(no final response recorded)"
	}
	rem := max(len([]rune(marker))+4, budget-utf8.RuneCountInString(user))
	return user, quoteText(aText, rem, marker)
}

func tailText(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return "…[earlier output omitted]…\n" + string(runes[len(runes)-limit:])
}

func quoteText(value string, limit int, marker string) string {
	value = handoffTagPattern.ReplaceAllString(sanitizeControlChars(value), "factory_handoff_request")
	value = handoffHeadingPattern.ReplaceAllString(value, `$1\#`)
	return clipText(value, limit, marker)
}

func quoteLine(value string, limit int) string {
	return quoteText(strings.Join(strings.Fields(value), " "), limit, lineClipMarker)
}

func clipText(value string, limit int, marker string) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	mLen := utf8.RuneCountInString(marker)
	if limit <= mLen {
		return string(runes[:max(0, limit)])
	}
	keep := limit - mLen
	head := keep / 2
	return string(runes[:head]) + marker + string(runes[len(runes)-(keep-head):])
}

func sanitizeControlChars(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
