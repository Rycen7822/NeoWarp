package maintenance

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

// NeedsYouKind classifies a cross-bot action waiting on the owner.
type NeedsYouKind string

const (
	NeedsYouApproval      NeedsYouKind = "approval"
	NeedsYouEscalation    NeedsYouKind = "escalation"
	NeedsYouItem          NeedsYouKind = "item"
	NeedsYouSkillProposal NeedsYouKind = "skill_proposal"
)

// NeedsYouEntry represents one actionable item surfaced in the cross-bot Needs-you queue.
type NeedsYouEntry struct {
	Kind      NeedsYouKind `json:"kind"`
	ID        string       `json:"id"`
	BotID     string       `json:"bot_id,omitempty"`
	BotName   string       `json:"bot_name,omitempty"`
	Urgency   string       `json:"urgency"`
	Title     string       `json:"title"`
	Summary   string       `json:"summary,omitempty"`
	CreatedAt time.Time    `json:"created_at"`
}

// DigestSection identifies one bucket in the Chief of Staff digest.
type DigestSection string

const (
	DigestNow          DigestSection = "now"
	DigestToday        DigestSection = "today"
	DigestBeingHandled DigestSection = "being_handled"
	DigestDone         DigestSection = "done"
)

// DigestEntry summarizes one item inside a Chief of Staff digest section.
type DigestEntry struct {
	Section   DigestSection `json:"section"`
	Kind      string        `json:"kind"`
	ID        string        `json:"id"`
	BotID     string        `json:"bot_id,omitempty"`
	BotName   string        `json:"bot_name,omitempty"`
	Title     string        `json:"title"`
	Status    string        `json:"status"`
	Urgency   string        `json:"urgency,omitempty"`
	Timestamp time.Time     `json:"timestamp"`
}

// ChiefOfStaffDigest groups cross-bot operational status into Now, Today,
// Being handled, and Done.
type ChiefOfStaffDigest struct {
	GeneratedAt  time.Time     `json:"generated_at"`
	Now          []DigestEntry `json:"now"`
	Today        []DigestEntry `json:"today"`
	BeingHandled []DigestEntry `json:"being_handled"`
	Done         []DigestEntry `json:"done"`
}

// ChiefOfStaff aggregates Needs-you items and builds operational digests across
// all active (non-paused) bots in NeoWarp.
type ChiefOfStaff struct {
	db     *sql.DB
	policy *policy.Engine
	nowFn  func() time.Time
}

// NewChiefOfStaff constructs a cross-bot ChiefOfStaff backed by db and optional policyEngine.
func NewChiefOfStaff(db *sql.DB, policyEngine *policy.Engine, nowFn func() time.Time) *ChiefOfStaff {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &ChiefOfStaff{
		db:     db,
		policy: policyEngine,
		nowFn:  nowFn,
	}
}

// AggregateNeedsYou collects all pending approvals, unread orchestrator
// escalations/questions, active non-snoozed needs-you items, and pending
// skill proposals across every non-paused bot.
func (c *ChiefOfStaff) AggregateNeedsYou(ctx context.Context) ([]NeedsYouEntry, error) {
	now := c.nowFn().UTC()
	activeBots, err := c.activeBotNames(ctx)
	if err != nil {
		return nil, err
	}

	var entries []NeedsYouEntry

	if c.policy != nil {
		for _, p := range c.policy.PendingApprovals() {
			botName := ""
			if p.BotID != "" {
				name, ok := activeBots[p.BotID]
				if !ok {
					continue
				}
				botName = name
			}
			urgency := "high"
			if p.RequiredLevel == policy.LevelL3 {
				urgency = "urgent"
			}
			title := strings.TrimSpace(p.Preview.Summary)
			if title == "" {
				title = fmt.Sprintf("Approve %s (%s)", p.Action, p.RequiredLevel)
			}
			entries = append(entries, NeedsYouEntry{
				Kind:      NeedsYouApproval,
				ID:        p.RequestID,
				BotID:     p.BotID,
				BotName:   botName,
				Urgency:   urgency,
				Title:     title,
				Summary:   strings.TrimSpace(p.Preview.CommandPreview),
				CreatedAt: p.CreatedAt,
			})
		}
	}

	escalations, err := c.queryUnreadEscalations(ctx)
	if err != nil {
		return nil, err
	}
	entries = append(entries, escalations...)

	items, err := c.queryNeedsYouItems(ctx, now)
	if err != nil {
		return nil, err
	}
	entries = append(entries, items...)

	proposals, err := c.queryPendingProposals(ctx)
	if err != nil {
		return nil, err
	}
	entries = append(entries, proposals...)

	sort.Slice(entries, func(i, j int) bool {
		ui, uj := urgencyRank(entries[i].Urgency), urgencyRank(entries[j].Urgency)
		if ui != uj {
			return ui > uj
		}
		ki, kj := needsYouKindRank(entries[i].Kind), needsYouKindRank(entries[j].Kind)
		if ki != kj {
			return ki > kj
		}
		if !entries[i].CreatedAt.Equal(entries[j].CreatedAt) {
			return entries[i].CreatedAt.Before(entries[j].CreatedAt)
		}
		return entries[i].ID < entries[j].ID
	})
	return entries, nil
}

// BuildDigest constructs the cross-bot Chief of Staff digest grouped into Now,
// Today, Being handled, and Done (items completed within lookback, default 24h).
func (c *ChiefOfStaff) BuildDigest(ctx context.Context, lookback time.Duration) (ChiefOfStaffDigest, error) {
	if lookback <= 0 {
		lookback = 24 * time.Hour
	}
	now := c.nowFn().UTC()
	digest := ChiefOfStaffDigest{GeneratedAt: now}

	needsYou, err := c.AggregateNeedsYou(ctx)
	if err != nil {
		return ChiefOfStaffDigest{}, err
	}
	seenIDs := make(map[string]bool, len(needsYou))
	for _, ny := range needsYou {
		seenIDs[string(ny.Kind)+":"+ny.ID] = true
		entry := DigestEntry{
			Kind:      string(ny.Kind),
			ID:        ny.ID,
			BotID:     ny.BotID,
			BotName:   ny.BotName,
			Title:     ny.Title,
			Status:    "needs-you",
			Urgency:   ny.Urgency,
			Timestamp: ny.CreatedAt,
		}
		if ny.Kind == NeedsYouApproval || ny.Kind == NeedsYouEscalation || ny.Urgency == "urgent" || ny.Urgency == "high" {
			entry.Section = DigestNow
			digest.Now = append(digest.Now, entry)
		} else {
			entry.Section = DigestToday
			digest.Today = append(digest.Today, entry)
		}
	}

	rows, err := c.db.QueryContext(ctx, `
		SELECT i.uid, i.bot_id, b.name, i.title, i.status, i.urgency,
		       COALESCE(i.closed_at, i.updated_at)
		FROM bot_items i
		JOIN bots b ON b.id = i.bot_id
		WHERE b.paused = 0
		  AND i.status IN ('in-progress', 'waiting', 'done')
		ORDER BY i.updated_at DESC, i.uid ASC`)
	if err != nil {
		return ChiefOfStaffDigest{}, err
	}
	defer rows.Close()

	doneCutoff := now.Add(-lookback)
	for rows.Next() {
		var uid, botID, botName, title, status, urgency, tsRaw string
		if err := rows.Scan(&uid, &botID, &botName, &title, &status, &urgency, &tsRaw); err != nil {
			return ChiefOfStaffDigest{}, err
		}
		if seenIDs["item:"+uid] {
			continue
		}
		ts, _ := time.Parse(time.RFC3339Nano, tsRaw)
		entry := DigestEntry{
			Kind:      "item",
			ID:        uid,
			BotID:     botID,
			BotName:   botName,
			Title:     title,
			Status:    status,
			Urgency:   urgency,
			Timestamp: ts,
		}
		switch status {
		case "in-progress":
			if urgency == "urgent" {
				entry.Section = DigestNow
				digest.Now = append(digest.Now, entry)
			} else {
				entry.Section = DigestBeingHandled
				digest.BeingHandled = append(digest.BeingHandled, entry)
			}
		case "waiting":
			entry.Section = DigestToday
			digest.Today = append(digest.Today, entry)
		case "done":
			if !ts.Before(doneCutoff) {
				entry.Section = DigestDone
				digest.Done = append(digest.Done, entry)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return ChiefOfStaffDigest{}, err
	}

	dueSchedules, err := c.queryDueSchedulesToday(ctx, now)
	if err != nil {
		return ChiefOfStaffDigest{}, err
	}
	digest.Today = append(digest.Today, dueSchedules...)

	return digest, nil
}

func (c *ChiefOfStaff) activeBotNames(ctx context.Context) (map[string]string, error) {
	rows, err := c.db.QueryContext(ctx, `SELECT id, name FROM bots WHERE paused = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]string)
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

func (c *ChiefOfStaff) queryUnreadEscalations(ctx context.Context) ([]NeedsYouEntry, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT m.id, r.bot_id, b.name, m.priority, m.subject, m.body, m.created_at
		FROM bot_orchestration_messages m
		JOIN bot_orchestration_runs r ON r.id = m.run_id
		JOIN bots b ON b.id = r.bot_id
		WHERE b.paused = 0
		  AND r.status = 'active'
		  AND m.read = 0
		  AND m.type IN ('escalation', 'decision_gate', 'question')
		ORDER BY m.sequence ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NeedsYouEntry
	for rows.Next() {
		var id, botID, botName, priority, subject, body, createdRaw string
		if err := rows.Scan(&id, &botID, &botName, &priority, &subject, &body, &createdRaw); err != nil {
			return nil, err
		}
		ts, _ := time.Parse(time.RFC3339Nano, createdRaw)
		out = append(out, NeedsYouEntry{
			Kind:      NeedsYouEscalation,
			ID:        id,
			BotID:     botID,
			BotName:   botName,
			Urgency:   priority,
			Title:     subject,
			Summary:   truncateRunes(body, 200),
			CreatedAt: ts,
		})
	}
	return out, rows.Err()
}

func (c *ChiefOfStaff) queryNeedsYouItems(ctx context.Context, now time.Time) ([]NeedsYouEntry, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT i.uid, i.bot_id, b.name, i.urgency, i.title, i.description, i.updated_at
		FROM bot_items i
		JOIN bots b ON b.id = i.bot_id
		WHERE b.paused = 0
		  AND i.status = 'needs-you'
		  AND (i.snoozed_until IS NULL OR i.snoozed_until = '' OR i.snoozed_until <= ?)
		ORDER BY i.updated_at ASC, i.uid ASC`, now.Format(tsFormat))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NeedsYouEntry
	for rows.Next() {
		var uid, botID, botName, urgency, title, desc, tsRaw string
		if err := rows.Scan(&uid, &botID, &botName, &urgency, &title, &desc, &tsRaw); err != nil {
			return nil, err
		}
		ts, _ := time.Parse(time.RFC3339Nano, tsRaw)
		out = append(out, NeedsYouEntry{
			Kind:      NeedsYouItem,
			ID:        uid,
			BotID:     botID,
			BotName:   botName,
			Urgency:   urgency,
			Title:     title,
			Summary:   truncateRunes(desc, 200),
			CreatedAt: ts,
		})
	}
	return out, rows.Err()
}

func (c *ChiefOfStaff) queryPendingProposals(ctx context.Context) ([]NeedsYouEntry, error) {
	rows, err := c.db.QueryContext(ctx, `
		SELECT p.id, p.bot_id, b.name, p.skill_name, p.summary, p.created_at
		FROM bot_skill_proposals p
		JOIN bots b ON b.id = p.bot_id
		WHERE b.paused = 0 AND p.status = 'pending'
		ORDER BY p.created_at ASC, p.id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NeedsYouEntry
	for rows.Next() {
		var id, botID, botName, skillName, summary, createdRaw string
		if err := rows.Scan(&id, &botID, &botName, &skillName, &summary, &createdRaw); err != nil {
			return nil, err
		}
		ts, _ := time.Parse(time.RFC3339Nano, createdRaw)
		out = append(out, NeedsYouEntry{
			Kind:      NeedsYouSkillProposal,
			ID:        id,
			BotID:     botID,
			BotName:   botName,
			Urgency:   "normal",
			Title:     "Skill proposal: " + skillName,
			Summary:   summary,
			CreatedAt: ts,
		})
	}
	return out, rows.Err()
}

func (c *ChiefOfStaff) queryDueSchedulesToday(ctx context.Context, now time.Time) ([]DigestEntry, error) {
	horizon := now.Add(24 * time.Hour).Format(tsFormat)
	rows, err := c.db.QueryContext(ctx, `
		SELECT s.id, s.bot_id, b.name, s.name, s.next_run_at
		FROM bot_schedules s
		JOIN bots b ON b.id = s.bot_id
		WHERE b.paused = 0
		  AND s.enabled = 1
		  AND s.next_run_at IS NOT NULL
		  AND s.next_run_at != ''
		  AND s.next_run_at <= ?
		ORDER BY s.next_run_at ASC, s.id ASC`, horizon)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DigestEntry
	for rows.Next() {
		var id, botID, botName, name, nextRaw string
		if err := rows.Scan(&id, &botID, &botName, &name, &nextRaw); err != nil {
			return nil, err
		}
		ts, _ := time.Parse(time.RFC3339Nano, nextRaw)
		out = append(out, DigestEntry{
			Section:   DigestToday,
			Kind:      "schedule",
			ID:        id,
			BotID:     botID,
			BotName:   botName,
			Title:     name,
			Status:    "scheduled",
			Urgency:   "normal",
			Timestamp: ts,
		})
	}
	return out, rows.Err()
}

func urgencyRank(u string) int {
	switch strings.ToLower(strings.TrimSpace(u)) {
	case "urgent":
		return 3
	case "high":
		return 2
	default:
		return 1
	}
}

func needsYouKindRank(k NeedsYouKind) int {
	switch k {
	case NeedsYouApproval:
		return 4
	case NeedsYouEscalation:
		return 3
	case NeedsYouItem:
		return 2
	case NeedsYouSkillProposal:
		return 1
	default:
		return 0
	}
}
