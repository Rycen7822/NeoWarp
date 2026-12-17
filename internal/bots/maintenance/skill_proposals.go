package maintenance

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	// MaxSkillNameLen bounds a proposed skill slug length.
	MaxSkillNameLen = 64
	// MaxSkillContentBytes bounds a proposed SKILL.md document size.
	MaxSkillContentBytes = 64 * 1024
)

var (
	// ErrInvalidSkillProposal indicates invalid skill name, summary, or content.
	ErrInvalidSkillProposal = errors.New("bots/maintenance: invalid skill proposal")
	// ErrProposalNotFound indicates the requested bot_skill_proposals row does not exist.
	ErrProposalNotFound = errors.New("bots/maintenance: skill proposal not found")
	// ErrProposalAlreadyDecided indicates the proposal is no longer pending.
	ErrProposalAlreadyDecided = errors.New("bots/maintenance: skill proposal already decided")
	// ErrSkillPermissionEscalation indicates a SKILL.md attempted to grant or escalate privileges.
	ErrSkillPermissionEscalation = errors.New("bots/maintenance: skill proposal cannot grant or escalate permissions")
	// ErrSkillContainsSecret indicates a proposed SKILL.md contained a secret-like credential.
	ErrSkillContainsSecret = errors.New("bots/maintenance: skill proposal contains secret-like value")

	reSlugNonAlnum  = regexp.MustCompile(`[^a-z0-9]+`)
	reWorkflowCue   = regexp.MustCompile(`(?i)\b(?:always|whenever|steps?:|checklist|workflow|procedure|before|after|remember to)\b`)
	reForbiddenPerm = map[string]struct{}{
		"permission_mode":        {},
		"permissions":            {},
		"allow_worker_approvals": {},
		"auto_approve":           {},
		"tools_grant":            {},
		"grant_tools":            {},
		"allowed_tools":          {},
		"policy_level":           {},
		"risk_level":             {},
		"bypass_approvals":       {},
		"unsafe":                 {},
	}
)

// SkillOperation enumerates the lifecycle change a skill proposal applies on approval.
type SkillOperation string

const (
	SkillOpAdd    SkillOperation = "add"
	SkillOpUpdate SkillOperation = "update"
	SkillOpRemove SkillOperation = "remove"
)

// SkillEvidence records one owner conversation citation backing a skill proposal.
type SkillEvidence struct {
	ConversationID string         `json:"conversation_id,omitempty"`
	Title          string         `json:"title,omitempty"`
	Snippet        string         `json:"snippet,omitempty"`
	Operation      SkillOperation `json:"operation,omitempty"`
	ObservedAt     string         `json:"observed_at,omitempty"`
}

// SkillProposal mirrors a bot_skill_proposals row queued for human review.
type SkillProposal struct {
	ID        string          `json:"id"`
	BotID     string          `json:"bot_id"`
	SkillName string          `json:"skill_name"`
	Operation SkillOperation  `json:"operation"`
	Summary   string          `json:"summary"`
	ContentMD string          `json:"content_md"`
	Evidence  []SkillEvidence `json:"evidence"`
	Status    string          `json:"status"`
	ItemUID   string          `json:"item_uid,omitempty"`
	CreatedAt time.Time       `json:"created_at"`
	DecidedAt *time.Time      `json:"decided_at,omitempty"`
}

// DraftSkillProposalRequest supplies inputs to queue a new pending skill proposal.
type DraftSkillProposalRequest struct {
	BotID     string
	SkillName string
	Operation SkillOperation
	Summary   string
	ContentMD string
	Evidence  []SkillEvidence
	ItemUID   string
}

// SkillProposalStore manages automatic skill proposal drafting and human review
// backed by the bot_skill_proposals table. Proposals are NEVER auto-installed.
type SkillProposalStore struct {
	db    *sql.DB
	nowFn func() time.Time
}

// NewSkillProposalStore constructs a SkillProposalStore backed by db.
func NewSkillProposalStore(db *sql.DB, nowFn func() time.Time) *SkillProposalStore {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &SkillProposalStore{db: db, nowFn: nowFn}
}

// ValidateSkillName enforces safe lowercase kebab-case skill folder names.
func ValidateSkillName(name string) error {
	if len(name) == 0 || len(name) > MaxSkillNameLen {
		return fmt.Errorf("%w: skill name length %d", ErrInvalidSkillProposal, len(name))
	}
	if err := home.ValidateSlug(name); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSkillProposal, err)
	}
	return nil
}

// DraftProposal validates and queues a pending skill proposal in SQLite without
// touching the bot's skills/ directory on disk.
func (s *SkillProposalStore) DraftProposal(ctx context.Context, req DraftSkillProposalRequest) (SkillProposal, error) {
	if strings.TrimSpace(req.BotID) == "" {
		return SkillProposal{}, fmt.Errorf("%w: bot_id is required", ErrInvalidSkillProposal)
	}
	skillName := strings.TrimSpace(req.SkillName)
	if err := ValidateSkillName(skillName); err != nil {
		return SkillProposal{}, err
	}
	summary := strings.TrimSpace(req.Summary)
	if summary == "" {
		return SkillProposal{}, fmt.Errorf("%w: summary is required", ErrInvalidSkillProposal)
	}
	if looksLikeSecretLine(summary) {
		return SkillProposal{}, ErrSkillContainsSecret
	}
	op := req.Operation
	if op == "" {
		op = SkillOpAdd
	}
	switch op {
	case SkillOpAdd, SkillOpUpdate, SkillOpRemove:
	default:
		return SkillProposal{}, fmt.Errorf("%w: unsupported operation %q", ErrInvalidSkillProposal, op)
	}

	content := req.ContentMD
	if op == SkillOpRemove {
		content = ""
	} else {
		var err error
		content, err = sanitizeSkillMarkdown(skillName, summary, content)
		if err != nil {
			return SkillProposal{}, err
		}
	}

	evidence := make([]SkillEvidence, len(req.Evidence))
	copy(evidence, req.Evidence)
	if len(evidence) == 0 {
		evidence = []SkillEvidence{{Operation: op}}
	} else {
		for i := range evidence {
			evidence[i].Operation = ""
		}
		evidence[0].Operation = op
	}
	evidenceRaw, err := json.Marshal(evidence)
	if err != nil {
		return SkillProposal{}, err
	}

	now := s.nowFn().UTC()
	id := newShortMaintID("sp")
	var itemArg any
	if strings.TrimSpace(req.ItemUID) != "" {
		itemArg = strings.TrimSpace(req.ItemUID)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO bot_skill_proposals (
			id, bot_id, skill_name, summary, content_md, evidence_json, status, item_uid, created_at
		) VALUES (?, ?, ?, ?, ?, ?, 'pending', ?, ?)`,
		id, req.BotID, skillName, summary, content, string(evidenceRaw), itemArg, now.Format(tsFormat),
	)
	if err != nil {
		return SkillProposal{}, err
	}
	return SkillProposal{
		ID:        id,
		BotID:     req.BotID,
		SkillName: skillName,
		Operation: op,
		Summary:   summary,
		ContentMD: content,
		Evidence:  evidence,
		Status:    "pending",
		ItemUID:   strings.TrimSpace(req.ItemUID),
		CreatedAt: now,
	}, nil
}

// AnalyzeOwnerHistoryForProposals runs a read-only, tool-free pattern detector
// over owner-filtered chats, drafting pending proposals for repeated procedural
// instructions appearing across at least two distinct owner chats.
func (s *SkillProposalStore) AnalyzeOwnerHistoryForProposals(
	ctx context.Context,
	botID string,
	chats []TidyUpChat,
	existingSkills []string,
) ([]SkillProposal, error) {
	if strings.TrimSpace(botID) == "" {
		return nil, fmt.Errorf("%w: bot_id is required", ErrInvalidSkillProposal)
	}
	existingSet := make(map[string]bool, len(existingSkills))
	for _, sk := range existingSkills {
		existingSet[strings.TrimSpace(sk)] = true
	}
	pending, err := s.ListPending(ctx, botID)
	if err != nil {
		return nil, err
	}
	pendingSet := make(map[string]bool, len(pending))
	for _, p := range pending {
		pendingSet[p.SkillName] = true
	}

	type candidate struct {
		slug     string
		summary  string
		steps    []string
		evidence []SkillEvidence
		chatSeen map[string]bool
	}
	candidates := make(map[string]*candidate)
	for chatIdx, chat := range chats {
		chatKey := chat.ConversationID
		if chatKey == "" {
			chatKey = fmt.Sprintf("chat-%d", chatIdx)
		}
		for _, line := range chat.Lines {
			if line.By != "owner" {
				continue
			}
			text := strings.TrimSpace(line.Text)
			if text == "" || looksLikeSecretLine(text) || !reWorkflowCue.MatchString(text) {
				continue
			}
			slug := deriveWorkflowSlug(text)
			if slug == "" || ValidateSkillName(slug) != nil {
				continue
			}
			cand := candidates[slug]
			if cand == nil {
				cand = &candidate{
					slug:     slug,
					summary:  truncateRunes(text, 120),
					chatSeen: make(map[string]bool),
				}
				candidates[slug] = cand
			}
			if !cand.chatSeen[chatKey] {
				cand.chatSeen[chatKey] = true
				cand.steps = append(cand.steps, text)
				cand.evidence = append(cand.evidence, SkillEvidence{
					ConversationID: chatKey,
					Title:          chat.Title,
					Snippet:        truncateRunes(text, 200),
				})
			}
		}
	}

	slugs := make([]string, 0, len(candidates))
	for slug := range candidates {
		slugs = append(slugs, slug)
	}
	sort.Strings(slugs)

	var drafted []SkillProposal
	for _, slug := range slugs {
		cand := candidates[slug]
		if len(cand.chatSeen) < 2 || pendingSet[slug] {
			continue
		}
		op := SkillOpAdd
		if existingSet[slug] {
			op = SkillOpUpdate
		}
		var body strings.Builder
		body.WriteString("# " + slug + "\n\n## Procedure\n\n")
		for _, step := range cand.steps {
			body.WriteString("- " + step + "\n")
		}
		prop, derr := s.DraftProposal(ctx, DraftSkillProposalRequest{
			BotID:     botID,
			SkillName: slug,
			Operation: op,
			Summary:   cand.summary,
			ContentMD: body.String(),
			Evidence:  cand.evidence,
		})
		if derr != nil {
			return drafted, derr
		}
		drafted = append(drafted, prop)
	}
	return drafted, nil
}

// Get loads a single skill proposal by ID.
func (s *SkillProposalStore) Get(ctx context.Context, proposalID string) (SkillProposal, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, bot_id, skill_name, summary, content_md, evidence_json,
		       status, COALESCE(item_uid, ''), created_at, COALESCE(decided_at, '')
		FROM bot_skill_proposals
		WHERE id = ?`, proposalID)
	prop, err := scanSkillProposal(row)
	if errors.Is(err, sql.ErrNoRows) {
		return SkillProposal{}, ErrProposalNotFound
	}
	return prop, err
}

// ListPending returns pending skill proposals (for botID when non-empty, or across all bots).
func (s *SkillProposalStore) ListPending(ctx context.Context, botID string) ([]SkillProposal, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(botID) != "" {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, bot_id, skill_name, summary, content_md, evidence_json,
			       status, COALESCE(item_uid, ''), created_at, COALESCE(decided_at, '')
			FROM bot_skill_proposals
			WHERE bot_id = ? AND status = 'pending'
			ORDER BY created_at DESC, rowid DESC`, botID)
	} else {
		rows, err = s.db.QueryContext(ctx, `
			SELECT id, bot_id, skill_name, summary, content_md, evidence_json,
			       status, COALESCE(item_uid, ''), created_at, COALESCE(decided_at, '')
			FROM bot_skill_proposals
			WHERE status = 'pending'
			ORDER BY created_at DESC, rowid DESC`)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SkillProposal
	for rows.Next() {
		p, serr := scanSkillProposal(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ApproveProposal validates ownership, path confinement, and frontmatter safety,
// atomically writes (or removes) <botFolder>/skills/<skill_name>/SKILL.md, and
// marks the proposal status='applied'. Approved skills NEVER grant or escalate
// tool or policy permissions.
func (s *SkillProposalStore) ApproveProposal(ctx context.Context, proposalID, botFolder string) (SkillProposal, error) {
	prop, err := s.Get(ctx, proposalID)
	if err != nil {
		return SkillProposal{}, err
	}
	if prop.Status != "pending" {
		return SkillProposal{}, fmt.Errorf("%w: status=%s", ErrProposalAlreadyDecided, prop.Status)
	}
	if err := ValidateSkillName(prop.SkillName); err != nil {
		return SkillProposal{}, err
	}
	if err := home.AssertBotOwnsHome(botFolder, prop.BotID); err != nil {
		return SkillProposal{}, err
	}
	root, err := pathguard.ResolveRootDir(botFolder, "bot home")
	if err != nil {
		return SkillProposal{}, err
	}

	skillsDir := filepath.Join(root, "skills")
	if info, lerr := os.Lstat(skillsDir); lerr == nil && pathguard.IsSymlinkOrReparsePoint(info) {
		return SkillProposal{}, fmt.Errorf("%w: skills directory is a symlink", pathguard.ErrTraversal)
	}
	skillDir := filepath.Join(skillsDir, prop.SkillName)
	skillMD := filepath.Join(skillDir, "SKILL.md")
	if !pathguard.IsStrictlyWithinRoot(root, skillDir) || !pathguard.IsStrictlyWithinRoot(root, skillMD) {
		return SkillProposal{}, fmt.Errorf("%w: %s", pathguard.ErrTraversal, prop.SkillName)
	}
	if info, lerr := os.Lstat(skillDir); lerr == nil && pathguard.IsSymlinkOrReparsePoint(info) {
		return SkillProposal{}, fmt.Errorf("%w: skill directory is a symlink", pathguard.ErrTraversal)
	}

	var cleanMD string
	if prop.Operation != SkillOpRemove {
		var serr error
		cleanMD, serr = sanitizeSkillMarkdown(prop.SkillName, prop.Summary, prop.ContentMD)
		if serr != nil {
			return SkillProposal{}, serr
		}
	}

	now := s.nowFn().UTC()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SkillProposal{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE bot_skill_proposals
		SET status = 'applied', decided_at = ?
		WHERE id = ? AND status = 'pending'`,
		now.Format(tsFormat), prop.ID,
	)
	if err != nil {
		return SkillProposal{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return SkillProposal{}, ErrProposalAlreadyDecided
	}

	if prop.Operation == SkillOpRemove {
		if err := os.RemoveAll(skillDir); err != nil {
			return SkillProposal{}, err
		}
	} else {
		if err := os.MkdirAll(skillDir, 0o700); err != nil {
			return SkillProposal{}, err
		}
		if info, lerr := os.Lstat(skillMD); lerr == nil && pathguard.IsSymlinkOrReparsePoint(info) {
			return SkillProposal{}, fmt.Errorf("%w: SKILL.md is a symlink", pathguard.ErrTraversal)
		}
		if err := pathguard.WriteFileAtomic(skillMD, []byte(cleanMD), 0o600); err != nil {
			return SkillProposal{}, err
		}
		prop.ContentMD = cleanMD
	}

	detailRaw, _ := json.Marshal(map[string]any{
		"proposal_id": prop.ID,
		"skill_name":  prop.SkillName,
		"operation":   prop.Operation,
	})
	_, _ = tx.ExecContext(ctx, `
		INSERT INTO bot_audit_events (
			bot_id, session_id, initiator_kind, action, risk_level, decision, detail_json, created_at
		) VALUES (?, '', 'person', 'skill_proposal.approve', 'L1', 'applied', ?, ?)`,
		prop.BotID, string(detailRaw), now.Format(tsFormat),
	)
	if err := tx.Commit(); err != nil {
		return SkillProposal{}, err
	}
	prop.Status = "applied"
	prop.DecidedAt = &now
	return prop, nil
}

// RejectProposal marks a pending skill proposal rejected without touching disk.
func (s *SkillProposalStore) RejectProposal(ctx context.Context, proposalID string) (SkillProposal, error) {
	prop, err := s.Get(ctx, proposalID)
	if err != nil {
		return SkillProposal{}, err
	}
	if prop.Status != "pending" {
		return SkillProposal{}, fmt.Errorf("%w: status=%s", ErrProposalAlreadyDecided, prop.Status)
	}
	now := s.nowFn().UTC()
	res, err := s.db.ExecContext(ctx, `
		UPDATE bot_skill_proposals
		SET status = 'rejected', decided_at = ?
		WHERE id = ? AND status = 'pending'`,
		now.Format(tsFormat), prop.ID,
	)
	if err != nil {
		return SkillProposal{}, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return SkillProposal{}, ErrProposalAlreadyDecided
	}
	prop.Status = "rejected"
	prop.DecidedAt = &now
	s.recordAudit(ctx, prop.BotID, "skill_proposal.reject", "rejected", map[string]any{
		"proposal_id": prop.ID,
		"skill_name":  prop.SkillName,
	})
	return prop, nil
}

func (s *SkillProposalStore) recordAudit(ctx context.Context, botID, action, decision string, detail map[string]any) {
	raw, _ := json.Marshal(detail)
	_, _ = s.db.ExecContext(ctx, `
		INSERT INTO bot_audit_events (
			bot_id, session_id, initiator_kind, action, risk_level, decision, detail_json, created_at
		) VALUES (?, '', 'person', ?, 'L1', ?, ?, ?)`,
		botID, action, decision, string(raw), s.nowFn().UTC().Format(tsFormat),
	)
}

func sanitizeSkillMarkdown(skillName, summary, content string) (string, error) {
	trimmed := strings.TrimSpace(strings.ReplaceAll(content, "\r\n", "\n"))
	if trimmed == "" {
		return "", fmt.Errorf("%w: content_md is required", ErrInvalidSkillProposal)
	}
	if len(trimmed) > MaxSkillContentBytes {
		return "", fmt.Errorf("%w: content exceeds %d bytes", ErrInvalidSkillProposal, MaxSkillContentBytes)
	}
	if looksLikeSecretLine(summary) || looksLikeSecretLine(trimmed) {
		return "", ErrSkillContainsSecret
	}

	body := trimmed
	if nl := strings.IndexByte(trimmed, '\n'); nl >= 0 && strings.TrimRight(trimmed[:nl], " \t") == "---" {
		lines := strings.Split(trimmed[nl+1:], "\n")
		endIdx := -1
		for i, line := range lines {
			if strings.TrimRight(line, " \t") == "---" {
				endIdx = i
				break
			}
		}
		if endIdx < 0 {
			return "", fmt.Errorf("%w: unterminated YAML frontmatter", ErrInvalidSkillProposal)
		}
		for _, line := range lines[:endIdx] {
			colon := strings.IndexByte(line, ':')
			if colon <= 0 {
				continue
			}
			key := strings.ToLower(strings.TrimSpace(line[:colon]))
			if _, forbidden := reForbiddenPerm[key]; forbidden {
				return "", fmt.Errorf("%w: frontmatter field %q", ErrSkillPermissionEscalation, key)
			}
		}
		body = strings.TrimSpace(strings.Join(lines[endIdx+1:], "\n"))
		if body == "" {
			return "", fmt.Errorf("%w: empty markdown body after frontmatter", ErrInvalidSkillProposal)
		}
	}

	safeSummary := strings.ReplaceAll(strings.ReplaceAll(summary, "\r", " "), "\n", " ")
	var out strings.Builder
	out.WriteString("---\n")
	out.WriteString("name: " + skillName + "\n")
	out.WriteString("description: " + strconv.Quote(safeSummary) + "\n")
	out.WriteString("---\n\n")
	out.WriteString(body)
	out.WriteByte('\n')
	return out.String(), nil
}

func deriveWorkflowSlug(text string) string {
	words := salvageKeyWords(text)
	if len(words) == 0 {
		return ""
	}
	list := make([]string, 0, len(words))
	for w := range words {
		list = append(list, w)
	}
	sort.Strings(list)
	if len(list) > 4 {
		list = list[:4]
	}
	slug := strings.Trim(reSlugNonAlnum.ReplaceAllString(strings.Join(list, "-"), "-"), "-")
	if len(slug) > MaxSkillNameLen {
		slug = strings.TrimRight(slug[:MaxSkillNameLen], "-")
	}
	return slug
}

func truncateRunes(s string, maxRunes int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxRunes {
		return string(r)
	}
	return string(r[:maxRunes])
}

type proposalScanner interface {
	Scan(dest ...any) error
}

func scanSkillProposal(s proposalScanner) (SkillProposal, error) {
	var p SkillProposal
	var evidenceRaw, createdRaw, decidedRaw string
	err := s.Scan(
		&p.ID, &p.BotID, &p.SkillName, &p.Summary, &p.ContentMD,
		&evidenceRaw, &p.Status, &p.ItemUID, &createdRaw, &decidedRaw,
	)
	if err != nil {
		return SkillProposal{}, err
	}
	if strings.TrimSpace(evidenceRaw) != "" {
		_ = json.Unmarshal([]byte(evidenceRaw), &p.Evidence)
	}
	p.Operation = SkillOpAdd
	if p.ContentMD == "" {
		p.Operation = SkillOpRemove
	}
	if len(p.Evidence) > 0 && p.Evidence[0].Operation != "" {
		p.Operation = p.Evidence[0].Operation
	}
	p.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	if strings.TrimSpace(decidedRaw) != "" {
		if t, perr := time.Parse(time.RFC3339Nano, decidedRaw); perr == nil {
			p.DecidedAt = &t
		}
	}
	return p, nil
}
