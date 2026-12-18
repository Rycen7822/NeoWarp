package maintenance

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/store/redact"
)

const (
	// TidyUpOpsMaxLoss caps the fraction of MEMORY.md facts that merge/retire ops may remove per run.
	TidyUpOpsMaxLoss = 0.25
	// TidyUpArchiveTopic is the memory/archive.md topic name holding retired/merged facts.
	TidyUpArchiveTopic = "archive"
	// TidyUpKeepSkip explains a non-failure skip protecting an owner decision line.
	TidyUpKeepSkip = "names a line that reads as your owner's decision, which stays"
	// SalvagePerProposal caps owner-decision candidates offered in one salvage proposal.
	SalvagePerProposal = 20
	// SalvageLineChars caps the character length of a restored salvage line.
	SalvageLineChars = 240
	// SalvageOverlap is the minimum keyword overlap ratio to flag a candidate as superseded.
	SalvageOverlap = 0.5

	tsFormat = "2006-01-02T15:04:05.000000000Z"
)

var (
	// ErrTidyUpMemoryChanged indicates live MEMORY.md diverged from the snapshot before apply.
	ErrTidyUpMemoryChanged = errors.New("bots/maintenance: MEMORY.md changed before tidy-up apply")
	// ErrTidyUpInvalidOps indicates the model reply did not contain a single valid JSON op array.
	ErrTidyUpInvalidOps = errors.New("bots/maintenance: tidy-up reply did not contain one JSON array")
	// ErrTidyUpAllSkipped indicates every operation in the tidy-up reply was skipped due to errors.
	ErrTidyUpAllSkipped = errors.New("bots/maintenance: all tidy-up operations were skipped")

	reTidyTopicName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	reKindPrefix    = regexp.MustCompile(`(?i)^(rule|prefers|decided|lesson|fact)(?:\s*\(([^()]{1,40})\))?\s*:\s*`)
	reStandingWords = regexp.MustCompile(
		`(?i)\b(?:always|never|from now on|don['\x{2019}]?t|do not|stop|must|only|instead of|use \S+ instead)\b`,
	)
	reOwnerRuleMarks = regexp.MustCompile(
		`(?i)\bowner rule\b|\bfrom now on\b|\bgoing forward\b|\bfor all future\b|\binstead of\b|` +
			`\buse\b[^.;]*\binstead\b|\bowner (?:said|says|wants|prefers|decided)\b`,
	)
	reRuleOpening = regexp.MustCompile(
		`(?i)(?:^|[:;.!?,(\x{2013}\x{2014}]\s*|\s-\s+)[*_]{0,2}(?:please[*_]{0,2}\s+[*_]{0,2})?` +
			`(?:always|never|don['\x{2019}]?t|do not|must|only|stop|from now on)(?:[^a-z0-9]|$)`,
	)
	reLeadingISODate  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}\s+`)
	reMultiSpaceTidy  = regexp.MustCompile(`\s+`)
	reSalvageReversal = regexp.MustCompile(`(?i)\b(?:reverted|dropped|no longer|instead|canceled|cancelled|superseded)\b`)
	reSalvageRef      = regexp.MustCompile(`(?i)#\d{2,6}\b|\bitem\s+#?\d{2,5}\b|\b(?:ctx|dispatch)_[0-9a-z]{6,}\b`)
	reSalvageNumbers  = regexp.MustCompile(`^\d+(?:(?:\s*,\s*|\s+and\s+|\s+)\d+)*$`)
	reFencedBlock     = regexp.MustCompile("(?m)^[ \t]*```[^\\n`]*\\n([\\s\\S]*?)^[ \t]*```")
	reOwnerRuleColon  = regexp.MustCompile(`(?i)\bowner rule\s*:`)

	salvageVerbs = []string{
		"pick", "picks", "picked",
		"decide", "decides", "decided",
		"chose", "chosen", "choose", "chooses",
		"prefer", "prefers", "preferred",
		"approve", "approves", "approved",
		"okayed", "ok'd",
		"reject", "rejects", "rejected",
		"decline", "declines", "declined",
		"agree", "agrees", "agreed",
		"confirm", "confirms", "confirmed",
		"rules", "ruled",
		"want", "wants", "wanted",
		"said", "says",
		"told", "tell", "tells",
		"ask", "asks", "asked",
		"sign off", "signs off", "signed off",
		"go with", "goes with", "went with",
	}

	salvageStopWords = map[string]struct{}{
		"the": {}, "and": {}, "for": {}, "with": {}, "that": {}, "this": {}, "from": {},
		"have": {}, "will": {}, "into": {}, "your": {}, "about": {}, "were": {}, "been": {},
		"they": {}, "them": {}, "then": {}, "than": {}, "when": {}, "what": {}, "only": {},
	}

	tidySecretRedactor = mustDefaultRedactor()

	tidyFolderLocksMu sync.Mutex
	tidyFolderLocks   = make(map[string]*sync.Mutex)
)

// ChatJournalItem represents one persisted chat turn message evaluated by OwnerChatLines.
type ChatJournalItem struct {
	ItemID           string
	Role             string
	TurnID           string
	UntaggedOwner    bool
	ExternalDelivery bool
	Text             string
	ObservedAt       time.Time
}

// ChatLine is a sanitized owner or bot line allowed into Nightly Tidy-Up input.
type ChatLine struct {
	By   string
	Text string
}

// TidyUpChat groups filtered owner-only lines from a single conversation.
type TidyUpChat struct {
	ConversationID string
	Title          string
	Lines          []ChatLine
}

// OwnerChatLines enforces the owner-only input barrier: it returns ONLY the
// owner's own untagged messages since `since` and the bot's replies in turns
// that contained exclusively owner input (never external mail, connector,
// automation, or tool-injected turns).
func OwnerChatLines(items []ChatJournalItem, since time.Time) []ChatLine {
	turnHasOwner := make(map[string]bool)
	turnTainted := make(map[string]bool)
	for _, it := range items {
		if it.TurnID == "" {
			continue
		}
		if it.ExternalDelivery {
			turnTainted[it.TurnID] = true
			continue
		}
		switch it.Role {
		case "user":
			if it.UntaggedOwner {
				turnHasOwner[it.TurnID] = true
			} else {
				turnTainted[it.TurnID] = true
			}
		case "system", "tool":
			turnTainted[it.TurnID] = true
		}
	}

	var out []ChatLine
	for _, it := range items {
		if it.ObservedAt.Before(since) || it.ExternalDelivery {
			continue
		}
		text := strings.TrimSpace(it.Text)
		if text == "" {
			continue
		}
		if it.Role == "user" && it.UntaggedOwner {
			out = append(out, ChatLine{By: "owner", Text: text})
			continue
		}
		if it.Role == "assistant" && it.TurnID != "" && turnHasOwner[it.TurnID] && !turnTainted[it.TurnID] {
			out = append(out, ChatLine{By: "bot", Text: text})
		}
	}
	return out
}

// MemoryLineKind parses a typed MEMORY.md fact prefix (Rule/Prefers/Decided/Lesson/Fact).
func MemoryLineKind(text string) (kind string, scope string) {
	m := reKindPrefix.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) < 2 {
		return "", ""
	}
	switch strings.ToLower(m[1]) {
	case "rule":
		kind = "rule"
	case "prefers":
		kind = "preference"
	case "decided":
		kind = "decision"
	case "lesson":
		kind = "lesson"
	case "fact":
		kind = "fact"
	}
	if len(m) >= 3 {
		scope = strings.TrimSpace(m[2])
	}
	return kind, scope
}

// IsOwnerRuleLine reports whether text is explicitly typed as an owner rule,
// preference, or decision, or opens with a standing instruction clause.
func IsOwnerRuleLine(text string) bool {
	kind, _ := MemoryLineKind(text)
	if kind == "rule" || kind == "preference" || kind == "decision" {
		return true
	}
	if reOwnerRuleMarks.MatchString(text) {
		return true
	}
	stripped := reLeadingISODate.ReplaceAllString(strings.TrimSpace(text), "")
	return reRuleOpening.MatchString(stripped)
}

// IsProtectedMemoryLine reports whether Nightly Tidy-Up must leave text untouched
// (owner rule/preference/decision lines or untyped lines with standing wording).
func IsProtectedMemoryLine(text string) bool {
	if IsOwnerRuleLine(text) {
		return true
	}
	kind, _ := MemoryLineKind(text)
	return kind == "" && reStandingWords.MatchString(text)
}

// MemorySnapshotLine represents one indexed MEMORY.md fact line with its L<n>#<4hex> ref.
type MemorySnapshotLine struct {
	Ref   string
	Raw   string
	Fact  home.MemoryFact
	After string
}

// BuildMemorySnapshot assigns stable L<n>#<4hex> references to every fact line in memory.
func BuildMemorySnapshot(memory string) []MemorySnapshotLine {
	lines := strings.Split(strings.ReplaceAll(memory, "\r\n", "\n"), "\n")
	prev := make([]string, len(lines))
	lastNonBlank := ""
	for i, line := range lines {
		prev[i] = lastNonBlank
		if strings.TrimSpace(line) != "" {
			lastNonBlank = line
		}
	}
	facts := home.ParseMemoryFacts(memory)
	out := make([]MemorySnapshotLine, 0, len(facts))
	for i, f := range facts {
		if f.LineIndex < 0 || f.LineIndex >= len(lines) {
			continue
		}
		raw := lines[f.LineIndex]
		out = append(out, MemorySnapshotLine{
			Ref:   fmt.Sprintf("L%d#%s", i+1, lineHash4(raw)),
			Raw:   raw,
			Fact:  f,
			After: prev[f.LineIndex],
		})
	}
	return out
}

// FormatMemorySnapshot renders numbered L<n>#<4hex> lines for the Tidy-Up prompt,
// annotating owner-decision lines marked by keepFn.
func FormatMemorySnapshot(snapshot []MemorySnapshotLine, keepFn func(string) bool) string {
	rows := make([]string, 0, len(snapshot))
	for _, s := range snapshot {
		line := s.Ref + " " + strings.TrimSpace(s.Raw)
		if keepFn != nil && keepFn(s.Fact.Text) {
			line += "  [keep: your owner's decision]"
		}
		rows = append(rows, line)
	}
	return strings.Join(rows, "\n")
}

// TidyUpOp describes a single merge, retire, or demote JSON operation from a Tidy-Up reply.
type TidyUpOp struct {
	Op     string   `json:"op"`
	Lines  []string `json:"lines,omitempty"`
	Keep   string   `json:"keep,omitempty"`
	Line   string   `json:"line,omitempty"`
	Reason string   `json:"reason,omitempty"`
	Range  []string `json:"range,omitempty"`
	Topic  string   `json:"topic,omitempty"`
}

// TidyUpPlan holds the validated MEMORY.md removals, topic filings, archive tags,
// and live-file verification groups produced by CheckTidyUpOps.
type TidyUpPlan struct {
	Change  home.MemoryChange
	Topics  map[string][]string
	Filed   map[string]bool
	Merged  map[string]bool
	Retired map[string]string
	Merges  int
	Groups  map[string][]string
}

// ParseTidyUpOps extracts the single top-level JSON array of operations from a
// model reply (preferring fenced blocks when present). Returns false when zero
// or multiple JSON arrays exist.
func ParseTidyUpOps(reply string) ([]json.RawMessage, bool) {
	var candidates []string
	if matches := reFencedBlock.FindAllStringSubmatch(reply, -1); len(matches) > 0 {
		for _, m := range matches {
			candidates = append(candidates, strings.TrimSpace(m[1]))
		}
	} else {
		candidates = topLevelJSONArrays(reply)
	}
	var arrays [][]json.RawMessage
	for _, span := range candidates {
		var arr []json.RawMessage
		if err := json.Unmarshal([]byte(span), &arr); err == nil {
			arrays = append(arrays, arr)
		}
	}
	if len(arrays) != 1 {
		return nil, false
	}
	return arrays[0], true
}

// CheckTidyUpOps validates each JSON operation against memory's L<n>#<4hex> snapshot.
// Invalid, hash-mismatched, protected, undated, owner-decision, secret-bearing, or
// over-budget operations are skipped individually without aborting valid ops.
func CheckTidyUpOps(memory string, rawOps []json.RawMessage, exempt func(string) bool) (TidyUpPlan, []string) {
	if exempt == nil {
		exempt = func(string) bool { return false }
	}
	snapshot := BuildMemorySnapshot(memory)
	byRef := make(map[string]MemorySnapshotLine, len(snapshot))
	byIdx := make(map[string]int, len(snapshot))
	groups := make(map[string][]MemorySnapshotLine)
	for i, s := range snapshot {
		byRef[s.Ref] = s
		byIdx[s.Ref] = i
		k := tidyFactKey(s.Raw)
		groups[k] = append(groups[k], s)
	}
	groupOf := func(s MemorySnapshotLine) []MemorySnapshotLine {
		if g := groups[tidyFactKey(s.Raw)]; len(g) > 0 {
			return g
		}
		return []MemorySnapshotLine{s}
	}
	ownerOnly := func(s MemorySnapshotLine) bool {
		return s.Fact.Date == "" || IsProtectedMemoryLine(s.Fact.Text)
	}
	ownerFixed := func(s MemorySnapshotLine) bool {
		for _, m := range groupOf(s) {
			if ownerOnly(m) {
				return true
			}
		}
		return false
	}
	fixed := func(s MemorySnapshotLine) bool {
		for _, m := range groupOf(s) {
			if ownerOnly(m) || exempt(m.Fact.Text) {
				return true
			}
		}
		return false
	}

	plan := TidyUpPlan{
		Topics:  make(map[string][]string),
		Filed:   make(map[string]bool),
		Merged:  make(map[string]bool),
		Retired: make(map[string]string),
		Groups:  make(map[string][]string),
	}
	lossCap := int(math.Floor(float64(len(snapshot)) * TidyUpOpsMaxLoss))
	if lossCap < 1 {
		lossCap = 1
	}
	lost := 0
	used := make(map[string]bool)
	var removed []MemorySnapshotLine
	var keeps []MemorySnapshotLine
	var skipped []string

	take := func(lines []MemorySnapshotLine) {
		for _, l := range lines {
			used[l.Ref] = true
			removed = append(removed, l)
		}
	}

	resolveNamed := func(refs []string) ([]MemorySnapshotLine, string) {
		seenRef := make(map[string]bool, len(refs))
		var picked []MemorySnapshotLine
		for _, rawRef := range refs {
			ref := strings.TrimSpace(rawRef)
			if seenRef[ref] {
				return nil, "names a line twice"
			}
			seenRef[ref] = true
			s, ok := byRef[ref]
			if !ok {
				return nil, "names a line MEMORY.md no longer has"
			}
			picked = append(picked, s)
		}
		seenFound := make(map[string]bool)
		var found []MemorySnapshotLine
		for _, p := range picked {
			for _, m := range groupOf(p) {
				if !seenFound[m.Ref] {
					seenFound[m.Ref] = true
					found = append(found, m)
				}
			}
		}
		for _, l := range found {
			if used[l.Ref] {
				return nil, "names a line an earlier op took"
			}
		}
		for _, l := range found {
			for _, m := range groupOf(l) {
				if exempt(m.Fact.Text) {
					return nil, TidyUpKeepSkip
				}
			}
		}
		for _, l := range found {
			if fixed(l) {
				return nil, "names your owner's rule or an undated line, which only your owner changes"
			}
		}
		for _, p := range picked {
			if len(groupOf(p)) > 1 {
				return nil, "names a line MEMORY.md states more than once; only your owner tidies those"
			}
		}
		for _, l := range found {
			if looksLikeSecretLine(l.Raw) || (l.After != "" && looksLikeSecretLine(l.After)) {
				return nil, "names a line that looks like a secret, or sits under one; only your owner moves it"
			}
		}
		return found, ""
	}

	applyOp := func(op TidyUpOp) string {
		switch op.Op {
		case "demote":
			topic := strings.TrimSpace(op.Topic)
			if topic == TidyUpArchiveTopic || !reTidyTopicName.MatchString(topic) {
				return "names a topic NeoWarp cannot write"
			}
			var lines []MemorySnapshotLine
			if len(op.Range) > 0 {
				if len(op.Range) != 2 {
					return "names a malformed range"
				}
				from, okFrom := byIdx[strings.TrimSpace(op.Range[0])]
				to, okTo := byIdx[strings.TrimSpace(op.Range[1])]
				if !okFrom || !okTo || to < from {
					return "names a range MEMORY.md no longer has"
				}
				collect := func(stays func(MemorySnapshotLine) bool) []MemorySnapshotLine {
					var res []MemorySnapshotLine
					seen := make(map[string]bool)
					for _, s := range snapshot[from : to+1] {
						if stays(s) || len(groupOf(s)) != 1 || looksLikeSecretLine(s.Raw) ||
							(s.After != "" && looksLikeSecretLine(s.After)) {
							continue
						}
						if !used[s.Ref] && !seen[s.Ref] {
							seen[s.Ref] = true
							res = append(res, s)
						}
					}
					return res
				}
				lines = collect(fixed)
				if len(lines) == 0 && len(collect(ownerFixed)) > 0 {
					return TidyUpKeepSkip
				}
			} else {
				var errMsg string
				lines, errMsg = resolveNamed(op.Lines)
				if errMsg != "" {
					return errMsg
				}
			}
			if len(lines) == 0 {
				return "moves nothing"
			}
			take(lines)
			for _, l := range lines {
				plan.Topics[topic] = append(plan.Topics[topic], strings.TrimRight(l.Raw, " \t\r"))
				plan.Filed[tidyFactKey(l.Raw)] = true
			}
			return ""

		case "retire":
			if !isValidRetireReason(op.Reason) || strings.TrimSpace(op.Line) == "" {
				return "is not an op NeoWarp knows"
			}
			found, errMsg := resolveNamed([]string{op.Line})
			if errMsg != "" {
				return errMsg
			}
			if lost+len(found) > lossCap {
				return "takes out more lines than one tidy-up may"
			}
			take(found)
			for _, l := range found {
				plan.Retired[tidyFactKey(l.Raw)] = op.Reason
			}
			lost += len(found)
			return ""

		case "merge":
			if len(op.Lines) < 2 || len(op.Lines) > 8 || strings.TrimSpace(op.Keep) == "" {
				return "is not an op NeoWarp knows"
			}
			found, errMsg := resolveNamed(op.Lines)
			if errMsg != "" {
				return errMsg
			}
			keepRef := strings.TrimSpace(op.Keep)
			kept, ok := byRef[keepRef]
			inLines := false
			for _, r := range op.Lines {
				if strings.TrimSpace(r) == keepRef {
					inLines = true
					break
				}
			}
			if !ok || !inLines {
				return "keeps a line it does not name"
			}
			keptKey := tidyFactKey(kept.Raw)
			var going []MemorySnapshotLine
			for _, l := range found {
				if tidyFactKey(l.Raw) != keptKey {
					going = append(going, l)
				}
			}
			if len(going) == 0 {
				return "merges fewer than two different lines"
			}
			if lost+len(going) > lossCap {
				return "takes out more lines than one tidy-up may"
			}
			for _, m := range groupOf(kept) {
				keeps = append(keeps, m)
				used[m.Ref] = true
			}
			take(going)
			lost += len(going)
			for _, l := range going {
				plan.Merged[tidyFactKey(l.Raw)] = true
			}
			plan.Merges++
			return ""

		default:
			return "is not an op NeoWarp knows"
		}
	}

	for i, raw := range rawOps {
		var op TidyUpOp
		if err := json.Unmarshal(raw, &op); err != nil {
			skipped = append(skipped, fmt.Sprintf("op %d: is not an op NeoWarp knows", i+1))
			continue
		}
		if why := applyOp(op); why != "" {
			name := op.Op
			if name == "" {
				name = "op"
			}
			skipped = append(skipped, fmt.Sprintf("%s %d: %s", name, i+1, why))
		}
	}

	plan.Change = home.MemoryChange{
		Removed: make([]home.MemoryLine, 0, len(removed)),
	}
	for _, l := range removed {
		plan.Change.Removed = append(plan.Change.Removed, home.MemoryLine{Line: l.Raw, After: l.After})
	}
	allTouched := make([]string, 0, len(removed)+len(keeps))
	for _, l := range removed {
		allTouched = append(allTouched, l.Raw)
	}
	for _, l := range keeps {
		allTouched = append(allTouched, l.Raw)
	}
	plan.Groups = buildLineGroups(allTouched)
	return plan, skipped
}

// TidyUpApplyRequest supplies inputs for ApplyTidyUpOps.
type TidyUpApplyRequest struct {
	BotID  string
	Folder string
	Memory string
	Reply  string
	Today  string
	Exempt func(string) bool
	Record *home.MemoryRecord
}

// TidyUpApplyResult summarizes applied Tidy-Up writes and reversible history metadata.
type TidyUpApplyResult struct {
	HistoryID      string
	MemoryText     string
	Change         home.MemoryChange
	ArchivedLines  []string
	DemotedByTopic map[string][]string
	MergedCount    int
	RetiredCount   int
	Skipped        []string
}

// ApplyTidyUpOps parses and validates reply ops against req.Memory, writes
// memory/<topic>.md and memory/archive.md first so no fact is ever lost,
// atomically updates MEMORY.md, and appends a reversible tidy-up row to
// bot_memory_history compatible with home.MemoryRecord.Undo.
func ApplyTidyUpOps(
	ctx context.Context,
	db *sql.DB,
	nowFn func() time.Time,
	req TidyUpApplyRequest,
) (TidyUpApplyResult, error) {
	if req.BotID == "" || req.Folder == "" {
		return TidyUpApplyResult{}, errors.New("bots/maintenance: bot_id and folder are required")
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	today := strings.TrimSpace(req.Today)
	if today == "" {
		today = nowFn().UTC().Format("2006-01-02")
	}
	if err := home.AssertBotOwnsHome(req.Folder, req.BotID); err != nil {
		return TidyUpApplyResult{}, err
	}
	rawOps, ok := ParseTidyUpOps(req.Reply)
	if !ok {
		return TidyUpApplyResult{}, ErrTidyUpInvalidOps
	}
	plan, skipped := CheckTidyUpOps(req.Memory, rawOps, req.Exempt)
	var realSkips []string
	for _, s := range skipped {
		if !strings.HasSuffix(s, TidyUpKeepSkip) {
			realSkips = append(realSkips, s)
		}
	}
	if plan.Change.Empty() && len(realSkips) > 0 {
		return TidyUpApplyResult{Skipped: skipped}, fmt.Errorf("%w: %s", ErrTidyUpAllSkipped, realSkips[0])
	}
	if plan.Change.Empty() {
		return TidyUpApplyResult{MemoryText: req.Memory, Skipped: skipped}, nil
	}

	root, err := pathguard.ResolveRootDir(req.Folder, "bot home")
	if err != nil {
		return TidyUpApplyResult{}, err
	}

	var result TidyUpApplyResult
	runLocked := func() error {
		memPath := filepath.Join(root, "MEMORY.md")
		if err := rejectSymlink(memPath, "MEMORY.md"); err != nil {
			return err
		}
		liveBytes, err := os.ReadFile(memPath)
		if err != nil {
			return err
		}
		liveText := string(liveBytes)
		if !liveGroupsMatch(plan.Groups, liveText) {
			return ErrTidyUpMemoryChanged
		}
		for _, rem := range plan.Change.Removed {
			if looksLikeSecretLine(rem.Line) || (rem.After != "" && looksLikeSecretLine(rem.After)) {
				return ErrTidyUpMemoryChanged
			}
		}

		nextText := home.ApplyMemoryChange(liveText, plan.Change)
		actual := home.DiffMemoryFacts(liveText, nextText)
		if actual.Empty() {
			result = TidyUpApplyResult{MemoryText: liveText, Skipped: skipped}
			return nil
		}

		filesToWrite, archived := buildTidyUpFileLines(plan, actual.Removed, today)
		memDir := filepath.Join(root, "memory")
		if err := os.MkdirAll(memDir, 0o700); err != nil {
			return err
		}
		if err := rejectSymlink(memDir, "memory directory"); err != nil {
			return err
		}

		topicNames := make([]string, 0, len(filesToWrite))
		for name := range filesToWrite {
			topicNames = append(topicNames, name)
		}
		sort.Strings(topicNames)
		for _, name := range topicNames {
			target := filepath.Join(memDir, name+".md")
			if !pathguard.IsStrictlyWithinRoot(root, target) {
				return fmt.Errorf("%w: %s", pathguard.ErrTraversal, name)
			}
			if err := rejectSymlink(target, name); err != nil {
				return err
			}
			var existing *string
			if raw, rerr := os.ReadFile(target); rerr == nil {
				s := string(raw)
				existing = &s
			} else if !errors.Is(rerr, os.ErrNotExist) {
				return rerr
			}
			if updated, changed := appendTidyUpTopicText(name, existing, filesToWrite[name]); changed {
				if err := pathguard.WriteFileAtomic(target, []byte(updated), 0o600); err != nil {
					return err
				}
			}
		}

		latestBytes, err := os.ReadFile(memPath)
		if err != nil {
			return err
		}
		latestText := string(latestBytes)
		if latestText != liveText {
			if !liveGroupsMatch(plan.Groups, latestText) {
				return ErrTidyUpMemoryChanged
			}
			nextText = home.ApplyMemoryChange(latestText, plan.Change)
			actual = home.DiffMemoryFacts(latestText, nextText)
			if actual.Empty() {
				result = TidyUpApplyResult{MemoryText: latestText, Skipped: skipped}
				return nil
			}
		}

		if err := pathguard.WriteFileAtomic(memPath, []byte(nextText), 0o600); err != nil {
			return err
		}

		historyID, err := recordTidyUpHistory(ctx, db, nowFn, req.BotID, actual)
		if err != nil {
			return err
		}
		if req.Record != nil {
			retired := make([]string, 0, len(actual.Removed))
			for _, l := range actual.Removed {
				retired = append(retired, l.Line)
			}
			req.Record.ApplyTidyUpBaseline(req.BotID, nextText, retired)
		}

		demoted := make(map[string][]string, len(plan.Topics))
		for k, v := range plan.Topics {
			demoted[k] = append([]string(nil), v...)
		}
		result = TidyUpApplyResult{
			HistoryID:      historyID,
			MemoryText:     nextText,
			Change:         actual,
			ArchivedLines:  archived,
			DemotedByTopic: demoted,
			MergedCount:    plan.Merges,
			RetiredCount:   len(plan.Retired),
			Skipped:        skipped,
		}
		return nil
	}

	if req.Record != nil {
		if err := req.Record.WithBotLock(req.BotID, runLocked); err != nil {
			return TidyUpApplyResult{}, err
		}
	} else {
		unlock := lockTidyFolder(root)
		err := runLocked()
		unlock()
		if err != nil {
			return TidyUpApplyResult{}, err
		}
	}
	return result, nil
}

func lockTidyFolder(root string) func() {
	key := filepath.Clean(root)
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	tidyFolderLocksMu.Lock()
	l, ok := tidyFolderLocks[key]
	if !ok {
		l = &sync.Mutex{}
		tidyFolderLocks[key] = l
	}
	tidyFolderLocksMu.Unlock()
	l.Lock()
	return l.Unlock
}

// SalvageLineHash computes the stable identity hash for a moved journal line.
func SalvageLineHash(month, line string) string {
	sum := sha256.Sum256([]byte(month + "\n" + strings.TrimRight(line, " \t\r")))
	return hex.EncodeToString(sum[:])
}

// SalvageJournalLine pairs a memory/journal line with its optional YYYY-MM-DD date.
type SalvageJournalLine struct {
	Line string
	Date string
}

// NewSalvageDetector returns a zero-LLM predicate that matches lines reading as
// owner decisions (naming "owner" or any of ownerNames with decision verbs,
// attribution phrases like "approved by <owner>" / "per <owner>", quoted owner
// directives, "<owner>'s call/decision", or "owner rule:").
func NewSalvageDetector(ownerNames []string) func(string) bool {
	whoTerms := []string{"owner"}
	for _, n := range ownerNames {
		if t := strings.TrimSpace(strings.ToLower(n)); t != "" {
			whoTerms = append(whoTerms, t)
		}
	}
	return func(text string) bool {
		if reOwnerRuleColon.MatchString(text) {
			return true
		}
		lower := normalizeApostrophes(strings.ToLower(text))
		whoHits := findWholeTerms(lower, whoTerms, true)
		if len(whoHits) == 0 {
			return false
		}
		for _, hit := range whoHits {
			after := lower[hit.end:]
			if matchesOwnerVerbWithinClause(after) {
				return true
			}
			if matchesOwnerColonDirective(after, hit.term != "owner") {
				return true
			}
			if matchesOwnerPossessive(after) {
				return true
			}
			before := lower[:hit.start]
			if matchesByFromOwner(before) || matchesPerOwner(before) {
				return true
			}
		}
		return false
	}
}

// SalvageSupersededBy finds the latest journal entry dated after candidate.Date
// that reverses the same PR/item/dispatch ref or shares at least SalvageOverlap
// of its keywords. Returns empty string when no later entry supersedes it.
func SalvageSupersededBy(candidate SalvageJournalLine, journal []SalvageJournalLine) string {
	if candidate.Date == "" {
		return ""
	}
	candRefs := salvageRefsOf(candidate.Line)
	candWords := salvageKeyWords(salvageFactText(candidate.Line))
	var later []SalvageJournalLine
	for _, j := range journal {
		if j.Date != "" && j.Date > candidate.Date && j.Line != candidate.Line {
			later = append(later, j)
		}
	}
	sort.SliceStable(later, func(i, j int) bool { return later[i].Date < later[j].Date })
	for i := len(later) - 1; i >= 0; i-- {
		line := later[i].Line
		if reSalvageReversal.MatchString(line) {
			for ref := range salvageRefsOf(line) {
				if candRefs[ref] {
					return line
				}
			}
		}
		if salvageWordSimilarity(candWords, salvageKeyWords(salvageFactText(line))) >= SalvageOverlap {
			return line
		}
	}
	return ""
}

// ParseSalvageAnswer strictly parses an owner's exact reply choosing which of
// count (1..count) candidates to restore: "all"/"keep all", "none"/"keep none",
// or 1-based numbers separated by commas, spaces, or "and". Any other text
// (e.g. "keep all except 3") or out-of-range number returns (nil, false).
func ParseSalvageAnswer(text string, count int) ([]int, bool) {
	if count < 0 {
		return nil, false
	}
	answer := strings.TrimSpace(reMultiSpaceTidy.ReplaceAllString(strings.ToLower(text), " "))
	if answer == "all" || answer == "keep all" {
		out := make([]int, count)
		for i := 0; i < count; i++ {
			out[i] = i + 1
		}
		return out, true
	}
	if answer == "none" || answer == "keep none" {
		return []int{}, true
	}
	if !reSalvageNumbers.MatchString(answer) {
		return nil, false
	}
	seen := make(map[int]bool)
	var out []int
	for _, tok := range strings.FieldsFunc(answer, func(r rune) bool { return r < '0' || r > '9' }) {
		if tok == "" {
			continue
		}
		n, err := strconv.Atoi(tok)
		if err != nil || n < 1 || n > count {
			return nil, false
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out, true
}

func mustDefaultRedactor() *redact.Pipeline {
	p, err := redact.NewPipeline(redact.Config{})
	if err != nil {
		panic(err)
	}
	return p
}

func looksLikeSecretLine(line string) bool {
	if strings.TrimSpace(line) == "" {
		return false
	}
	res, err := tidySecretRedactor.RedactString(context.Background(), redact.SourceEvent, line)
	return err == nil && res.Stats.TotalMatches > 0
}

func lineHash4(raw string) string {
	sum := sha256.Sum256([]byte(strings.TrimRight(raw, " \t\r")))
	return hex.EncodeToString(sum[:2])
}

func tidyFactKey(raw string) string {
	facts := home.ParseMemoryFacts(raw)
	if len(facts) == 0 {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	text := home.DefuseSourceSeparator(facts[0].Text)
	return strings.ToLower(strings.TrimSpace(reMultiSpaceTidy.ReplaceAllString(text, " ")))
}

func isValidRetireReason(reason string) bool {
	switch reason {
	case "stale", "done", "wrong", "not-a-lesson":
		return true
	default:
		return false
	}
}

func topLevelJSONArrays(text string) []string {
	var spans []string
	depth := 0
	start := -1
	inString := false
	escaped := false
	for i := 0; i < len(text); i++ {
		ch := text[i]
		if inString {
			if escaped {
				escaped = false
			} else if ch == '\\' {
				escaped = true
			} else if ch == '"' {
				inString = false
			}
			continue
		}
		if ch == '"' && depth > 0 {
			inString = true
		} else if ch == '[' {
			if depth == 0 {
				start = i
			}
			depth++
		} else if ch == ']' && depth > 0 {
			depth--
			if depth == 0 {
				spans = append(spans, text[start:i+1])
			}
		}
	}
	return spans
}

func buildLineGroups(lines []string) map[string][]string {
	groups := make(map[string][]string)
	for _, l := range lines {
		k := tidyFactKey(l)
		groups[k] = append(groups[k], strings.TrimRight(l, " \t\r"))
	}
	for k := range groups {
		sort.Strings(groups[k])
	}
	return groups
}

func liveGroupsMatch(want map[string][]string, liveMemory string) bool {
	if len(want) == 0 {
		return true
	}
	liveLines := strings.Split(strings.ReplaceAll(liveMemory, "\r\n", "\n"), "\n")
	liveGroups := make(map[string][]string)
	for _, f := range home.ParseMemoryFacts(liveMemory) {
		if f.LineIndex >= 0 && f.LineIndex < len(liveLines) {
			raw := liveLines[f.LineIndex]
			k := tidyFactKey(raw)
			liveGroups[k] = append(liveGroups[k], strings.TrimRight(raw, " \t\r"))
		}
	}
	for k, wantLines := range want {
		got := liveGroups[k]
		if len(got) != len(wantLines) {
			return false
		}
		sort.Strings(got)
		for i := range wantLines {
			if got[i] != wantLines[i] {
				return false
			}
		}
	}
	return true
}

func buildTidyUpFileLines(plan TidyUpPlan, removed []home.MemoryLine, today string) (map[string][]string, []string) {
	files := make(map[string][]string, len(plan.Topics)+1)
	inTopics := make(map[string]bool)
	for topic, lines := range plan.Topics {
		cp := append([]string(nil), lines...)
		files[topic] = cp
		for _, l := range cp {
			inTopics[strings.TrimRight(l, " \t\r")] = true
		}
	}
	var archived []string
	for _, rem := range removed {
		trimmed := strings.TrimRight(rem.Line, " \t\r")
		k := tidyFactKey(trimmed)
		if plan.Filed[k] && inTopics[trimmed] {
			continue
		}
		if plan.Merged[k] {
			archived = append(archived, fmt.Sprintf("%s · merged %s", trimmed, today))
			continue
		}
		if reason, ok := plan.Retired[k]; ok {
			archived = append(archived, fmt.Sprintf("%s · retired (%s) %s", trimmed, reason, today))
			continue
		}
		archived = append(archived, fmt.Sprintf("%s · moved %s", trimmed, today))
	}
	if len(archived) > 0 {
		files[TidyUpArchiveTopic] = archived
	}
	return files, archived
}

func appendTidyUpTopicText(name string, existing *string, lines []string) (string, bool) {
	have := make(map[string]bool)
	if existing != nil {
		for _, l := range strings.Split(strings.ReplaceAll(*existing, "\r\n", "\n"), "\n") {
			have[strings.TrimSpace(l)] = true
		}
	}
	var adding []string
	for i, l := range lines {
		if have[strings.TrimSpace(l)] {
			continue
		}
		if i == 0 && existing != nil && strings.HasPrefix(l, "# ") {
			continue
		}
		adding = append(adding, l)
	}
	if len(adding) == 0 {
		return "", false
	}
	if existing == nil {
		heading := "# " + name + "\n"
		if name == TidyUpArchiveTopic {
			heading = "# Archive\n"
		}
		if strings.HasPrefix(adding[0], "# ") {
			heading = ""
		}
		return heading + strings.Join(adding, "\n") + "\n", true
	}
	return strings.TrimRight(*existing, " \t\r\n") + "\n" + strings.Join(adding, "\n") + "\n", true
}

func recordTidyUpHistory(
	ctx context.Context,
	db *sql.DB,
	nowFn func() time.Time,
	botID string,
	change home.MemoryChange,
) (string, error) {
	id := newShortMaintID("mh")
	if db == nil {
		return id, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	var maxVer int64
	if err := tx.QueryRowContext(
		ctx,
		`SELECT COALESCE(MAX(version), 0) FROM bot_memory_history WHERE bot_id = ?`,
		botID,
	).Scan(&maxVer); err != nil {
		_ = tx.Rollback()
		return "", err
	}
	authorRaw, _ := json.Marshal(home.MemoryAuthor{Kind: "tidy-up"})
	changeRaw, _ := json.Marshal(change)
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_memory_history (
			id, bot_id, version, author_kind, author_json, change_json, undoable, created_at
		) VALUES (?, ?, ?, 'tidy-up', ?, ?, 1, ?)`,
		id, botID, maxVer+1, string(authorRaw), string(changeRaw),
		nowFn().UTC().Format(tsFormat),
	); err != nil {
		_ = tx.Rollback()
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return id, nil
}

type termHit struct {
	term  string
	start int
	end   int
}

func normalizeApostrophes(s string) string {
	return strings.ReplaceAll(s, "\u2019", "'")
}

func isWordEdgeRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '-'
}

func findWholeTerms(text string, terms []string, skipCodeOwner bool) []termHit {
	var hits []termHit
	for _, term := range terms {
		if term == "" {
			continue
		}
		offset := 0
		for offset < len(text) {
			idx := strings.Index(text[offset:], term)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(term)
			offset = start + 1
			if start > 0 {
				prevRune, _ := utf8.DecodeLastRuneInString(text[:start])
				if isWordEdgeRune(prevRune) {
					continue
				}
			}
			if end < len(text) {
				nextRune, _ := utf8.DecodeRuneInString(text[end:])
				if isWordEdgeRune(nextRune) {
					continue
				}
			}
			if skipCodeOwner && term == "owner" && strings.HasSuffix(text[:start], "code ") {
				continue
			}
			hits = append(hits, termHit{term: term, start: start, end: end})
		}
	}
	return hits
}

func matchesOwnerVerbWithinClause(after string) bool {
	clauseEnd := len(after)
	for i := 0; i < len(after); i++ {
		if strings.ContainsRune(".;,:|\n", rune(after[i])) {
			clauseEnd = i
			break
		}
	}
	clause := after[:clauseEnd]
	for _, v := range salvageVerbs {
		for _, hit := range findWholeTerms(clause, []string{v}, false) {
			if len([]rune(clause[:hit.start])) <= 20 {
				return true
			}
		}
	}
	return false
}

func matchesOwnerColonDirective(after string, isNamedOwner bool) bool {
	trimmed := strings.TrimLeft(after, " \t")
	if !strings.HasPrefix(trimmed, ":") {
		return false
	}
	rest := strings.TrimLeft(trimmed[1:], " \t")
	if rest == "" {
		return false
	}
	if isNamedOwner {
		return true
	}
	r, _ := utf8.DecodeRuneInString(rest)
	return r == '"' || r == '\'' || r == '\u2018' || r == '\u201c'
}

func matchesOwnerPossessive(after string) bool {
	if !strings.HasPrefix(after, "'s") {
		return false
	}
	rest := strings.TrimLeft(after[2:], " \t")
	for _, noun := range []string{"call", "decision", "pick", "choice", "rule", "preference"} {
		if strings.HasPrefix(rest, noun) {
			end := len(noun)
			if end == len(rest) {
				return true
			}
			r, _ := utf8.DecodeRuneInString(rest[end:])
			if !isWordEdgeRune(r) {
				return true
			}
		}
	}
	return false
}

func matchesByFromOwner(before string) bool {
	trimmed := strings.TrimRight(before, " \t")
	if strings.HasSuffix(trimmed, " the") {
		trimmed = strings.TrimRight(trimmed[:len(trimmed)-4], " \t")
	} else if trimmed == "the" {
		return false
	}
	prepCut := -1
	for _, prep := range []string{" by", " from"} {
		if strings.HasSuffix(trimmed, prep) {
			prepCut = len(trimmed) - len(prep)
			break
		}
	}
	if prepCut <= 0 {
		return false
	}
	head := strings.TrimRight(trimmed[:prepCut], " \t")
	targets := append([]string{"go-ahead", "ok", "sign-off"}, salvageVerbs...)
	for _, term := range targets {
		if strings.HasSuffix(head, term) {
			start := len(head) - len(term)
			if start == 0 {
				return true
			}
			r, _ := utf8.DecodeLastRuneInString(head[:start])
			if !isWordEdgeRune(r) {
				return true
			}
		}
	}
	return false
}

func matchesPerOwner(before string) bool {
	trimmed := strings.TrimRight(before, " \t")
	if strings.HasSuffix(trimmed, " the") {
		trimmed = strings.TrimRight(trimmed[:len(trimmed)-4], " \t")
	}
	if !strings.HasSuffix(trimmed, "per") {
		return false
	}
	start := len(trimmed) - 3
	if start == 0 {
		return true
	}
	r, _ := utf8.DecodeLastRuneInString(trimmed[:start])
	return !isWordEdgeRune(r)
}

func salvageRefsOf(text string) map[string]bool {
	out := make(map[string]bool)
	for _, m := range reSalvageRef.FindAllString(text, -1) {
		norm := strings.ToLower(m)
		if strings.HasPrefix(norm, "item") {
			rest := strings.TrimLeft(strings.TrimSpace(norm[4:]), "#")
			norm = "item " + rest
		}
		out[norm] = true
	}
	return out
}

func salvageFactText(line string) string {
	facts := home.ParseMemoryFacts(line)
	if len(facts) > 0 {
		return facts[0].Text
	}
	return strings.TrimSpace(line)
}

func salvageKeyWords(text string) map[string]bool {
	out := make(map[string]bool)
	var buf strings.Builder
	flush := func() {
		if buf.Len() >= 3 {
			w := buf.String()
			if _, stop := salvageStopWords[w]; !stop {
				out[w] = true
			}
		}
		buf.Reset()
	}
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			buf.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func salvageWordSimilarity(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for k := range a {
		if b[k] {
			shared++
		}
	}
	denom := len(a)
	if len(b) < denom {
		denom = len(b)
	}
	return float64(shared) / float64(denom)
}

func newShortMaintID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "-" + hex.EncodeToString(b[:])
}
