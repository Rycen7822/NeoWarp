package prwatch

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// PR watch event types matching edge-triggered orchestrator watch semantics.
const (
	EventAddressed       = "addressed"
	EventReviewRequested = "review_requested"
	EventNewCommits      = "new_commits"
	EventCIFinished      = "ci_finished"
	EventClosed          = "closed"
	EventNeedsUser       = "needs_user"
)

// Default thresholds for PR watch attention and OpenSWE baby-sit caps.
const (
	DefaultNoChecksGrace       = 10 * time.Minute
	DefaultMaxMisses           = 6
	DefaultThreadsPerPage      = 100
	DefaultStuckAfter          = 30 * time.Minute
	DefaultReleaseGrace        = 10 * time.Minute
	DefaultMaxFixPushes        = 5
	DefaultMaxRetriesPerHead   = 3
	DefaultMaxAutoReviewTokens = int64(250_000)
	DefaultMaxAutoReviewTurns  = 12
)

// ReadStatus describes the outcome of reading a watched pull request.
type ReadStatus string

// Supported pull request read outcomes.
const (
	ReadFound      ReadStatus = "found"
	ReadNotFound   ReadStatus = "not_found"
	ReadUnreadable ReadStatus = "unreadable"
	ReadFetchError ReadStatus = "fetch_error"
)

// CI check summary states for the pull request head commit.
const (
	CINone    = "none"
	CIPending = "pending"
	CIPassed  = "passed"
	CIFailed  = "failed"
)

// Review decision and mergeability constants used by needs_user attention.
const (
	ReviewApproved         = "approved"
	ReviewRequired         = "review_required"
	ReviewChangesRequested = "changes_requested"

	MergeMergeable   = "mergeable"
	MergeConflicting = "conflicting"
	MergeBlocked     = "blocked"
	MergeBehind      = "behind"
)

// Readiness identifies the human action a pull request is ready for.
type Readiness string

// Supported pull request readiness states.
const (
	ReadyReview Readiness = "review"
	ReadyMerge  Readiness = "merge"
)

const (
	toldReview = "ready_for_review"
	toldMerge  = "ready_to_merge"
	toldUpdate = "needs_update"
	toldStuck  = "stuck:"
	toldLeft   = toldStuck + "left"
)

var (
	placeholderMarkers = []string{
		"<!-- robin-notification -->",
		"<!-- open-swe-reviewer-status",
		"<!-- open-swe-reviewer ",
		"<!-- robin-approves-note",
		"<!-- robin-app-result",
	}
	placeholderPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?is)^.{0,120}\bis (?:working|reviewing)\b[^\n]{0,40}(?:\.{3}|…)`),
		regexp.MustCompile(`(?i)Robin Review:\s*in progress`),
		regexp.MustCompile(`(?is)<!-- This is an auto-generated reply by CodeRabbit -->[\s\S]*?(?:Full review|Review) triggered\.`),
		regexp.MustCompile(`(?i)^(?:review|analysis)\s+in\s+progress(?:\.{3}|…)?$`),
	}
)

// Config controls edge-triggered judge timing and baby-sit safety caps.
type Config struct {
	Event               string        `json:"event,omitempty"`
	NoChecksGrace       time.Duration `json:"no_checks_grace,omitempty"`
	MaxMisses           int           `json:"max_misses,omitempty"`
	ThreadsPerPage      int           `json:"threads_per_page,omitempty"`
	StuckAfter          time.Duration `json:"stuck_after,omitempty"`
	ReleaseGrace        time.Duration `json:"release_grace,omitempty"`
	MaxFixPushes        int           `json:"max_fix_pushes,omitempty"`
	MaxRetriesPerHead   int           `json:"max_retries_per_head,omitempty"`
	MaxAutoReviewTokens int64         `json:"max_auto_review_tokens,omitempty"`
	MaxAutoReviewTurns  int           `json:"max_auto_review_turns,omitempty"`
}

// DefaultConfig returns a Config populated with standard AO and OpenSWE thresholds.
func DefaultConfig() Config {
	return Config{
		Event:               EventNeedsUser,
		NoChecksGrace:       DefaultNoChecksGrace,
		MaxMisses:           DefaultMaxMisses,
		ThreadsPerPage:      DefaultThreadsPerPage,
		StuckAfter:          DefaultStuckAfter,
		ReleaseGrace:        DefaultReleaseGrace,
		MaxFixPushes:        DefaultMaxFixPushes,
		MaxRetriesPerHead:   DefaultMaxRetriesPerHead,
		MaxAutoReviewTokens: DefaultMaxAutoReviewTokens,
		MaxAutoReviewTurns:  DefaultMaxAutoReviewTurns,
	}
}

func (c Config) normalized() Config {
	def := DefaultConfig()
	if strings.TrimSpace(c.Event) == "" {
		c.Event = def.Event
	}
	if c.NoChecksGrace <= 0 {
		c.NoChecksGrace = def.NoChecksGrace
	}
	if c.MaxMisses <= 0 {
		c.MaxMisses = def.MaxMisses
	}
	if c.ThreadsPerPage <= 0 {
		c.ThreadsPerPage = def.ThreadsPerPage
	}
	if c.StuckAfter <= 0 {
		c.StuckAfter = def.StuckAfter
	}
	if c.ReleaseGrace <= 0 {
		c.ReleaseGrace = def.ReleaseGrace
	}
	if c.MaxFixPushes <= 0 {
		c.MaxFixPushes = def.MaxFixPushes
	}
	if c.MaxRetriesPerHead <= 0 {
		c.MaxRetriesPerHead = def.MaxRetriesPerHead
	}
	if c.MaxAutoReviewTokens < 0 {
		c.MaxAutoReviewTokens = 0
	} else if c.MaxAutoReviewTokens == 0 {
		c.MaxAutoReviewTokens = def.MaxAutoReviewTokens
	}
	if c.MaxAutoReviewTurns < 0 {
		c.MaxAutoReviewTurns = 0
	} else if c.MaxAutoReviewTurns == 0 {
		c.MaxAutoReviewTurns = def.MaxAutoReviewTurns
	}
	return c
}

// Worker describes the active worker state attached to a watched pull request.
type Worker struct {
	Fixing       bool      `json:"fixing,omitempty"`
	Busy         bool      `json:"busy,omitempty"`
	BlockedAt    time.Time `json:"blocked_at,omitzero"`
	WaitingUntil time.Time `json:"waiting_until,omitzero"`
}

// Facts captures open pull request review, merge, comment, and worker facts.
type Facts struct {
	Draft           bool   `json:"draft,omitempty"`
	Review          string `json:"review,omitempty"`
	Merge           string `json:"merge,omitempty"`
	OpenComments    bool   `json:"open_comments,omitempty"`
	CommentsUnread  bool   `json:"comments_unread,omitempty"`
	CommentsPartial bool   `json:"comments_partial,omitempty"`
	Rereview        bool   `json:"rereview,omitempty"`
	Queued          bool   `json:"queued,omitempty"`
	Worker          Worker `json:"worker,omitzero"`
}

// Attention remembers what a needs_user watch has already reported per head SHA.
type Attention struct {
	Told         string    `json:"told,omitempty"`
	Problem      string    `json:"problem,omitempty"`
	ProblemSince time.Time `json:"problem_since,omitzero"`
	Head         string    `json:"head,omitempty"`
	Since        time.Time `json:"since,omitzero"`
	Busy         bool      `json:"busy,omitempty"`
	Worked       bool      `json:"worked,omitempty"`
	Left         time.Time `json:"left,omitzero"`
	Ready        Readiness `json:"ready,omitempty"`
	ReadyFor     string    `json:"ready_for,omitempty"`
	ReadyAt      time.Time `json:"ready_at,omitzero"`
}

// StuckSince returns when the current problem became stuck, or zero if not stuck.
func (a Attention) StuckSince(cfg Config) time.Time {
	c := cfg.normalized()
	switch {
	case a.Problem == "":
	case a.Told == toldLeft:
		return a.Left.Add(c.ReleaseGrace)
	case a.Told == toldStuck+a.Problem && !a.Busy:
		return a.ProblemSince.Add(c.StuckAfter)
	}
	return time.Time{}
}

// Seen holds edge-triggered PR watch observation state across polls.
type Seen struct {
	Head          string    `json:"head,omitempty"`
	ReviewRequest string    `json:"review_request,omitempty"`
	ThreadsFor    string    `json:"threads_for,omitempty"`
	ThreadsAt     time.Time `json:"threads_at,omitzero"`
	Misses        int       `json:"misses,omitempty"`
	Looked        bool      `json:"looked,omitempty"`
	SawOpen       bool      `json:"saw_open,omitempty"`
	NoChecks      string    `json:"no_checks,omitempty"`
	NoChecksAt    time.Time `json:"no_checks_at,omitzero"`
	ReportedCI    string    `json:"reported_ci,omitempty"`
	Needs         Attention `json:"needs,omitzero"`
}

// BotApproval identifies a bot-issued PR approval tied to a specific head commit.
type BotApproval struct {
	ReviewID string `json:"review_id"`
	Author   string `json:"author"`
	HeadSHA  string `json:"head_sha"`
}

// WatchState is the full persisted state evaluated and returned by Judge.
type WatchState struct {
	Seen                      Seen          `json:"seen,omitzero"`
	ConsecutiveFixPushes      int           `json:"consecutive_fix_pushes,omitempty"`
	RetriesForHead            int           `json:"retries_for_head,omitempty"`
	AutoReviewTokens          int64         `json:"auto_review_tokens,omitempty"`
	AutoReviewTurns           int           `json:"auto_review_turns,omitempty"`
	AutoReviewSpendMicroCents int64         `json:"auto_review_spend_micro_cents,omitempty"`
	BotApprovals              []BotApproval `json:"bot_approvals,omitempty"`
	StoppedReason             string        `json:"stopped_reason,omitempty"`
}

// Review represents a submitted PR review for rereview and bot approval tracking.
type Review struct {
	ReviewID  string `json:"review_id,omitempty"`
	Author    string `json:"author"`
	IsBot     bool   `json:"is_bot,omitempty"`
	State     string `json:"state"`
	TargetSHA string `json:"target_sha"`
}

// Comment represents an inbound PR or review comment checked for placeholders.
type Comment struct {
	ID     string `json:"id,omitempty"`
	Author string `json:"author"`
	IsBot  bool   `json:"is_bot,omitempty"`
	Body   string `json:"body"`
}

// Threads summarizes review thread resolution counts for addressed watches.
type Threads struct {
	Mine       int  `json:"mine,omitempty"`
	Resolved   int  `json:"resolved,omitempty"`
	Outdated   int  `json:"outdated,omitempty"`
	Replied    int  `json:"replied,omitempty"`
	Partial    bool `json:"partial,omitempty"`
	Read       int  `json:"read,omitempty"`
	Total      int  `json:"total,omitempty"`
	Actionable int  `json:"actionable,omitempty"`
}

// Open returns how many of the watched account's threads remain unanswered.
func (t Threads) Open() int {
	return t.Mine - t.Resolved - t.Outdated - t.Replied
}

// Snapshot is one point-in-time observation of a pull request passed into Judge.
type Snapshot struct {
	Read                           ReadStatus    `json:"read"`
	FetchErr                       error         `json:"-"`
	Merged                         bool          `json:"merged,omitempty"`
	Closed                         bool          `json:"closed,omitempty"`
	HeadSHA                        string        `json:"head_sha,omitempty"`
	CI                             string        `json:"ci,omitempty"`
	CIRun                          string        `json:"ci_run,omitempty"`
	UpdatedAt                      string        `json:"updated_at,omitempty"`
	ReviewRequestID                string        `json:"review_request_id,omitempty"`
	Facts                          Facts         `json:"facts,omitzero"`
	Threads                        Threads       `json:"threads,omitzero"`
	ThreadsRead                    bool          `json:"threads_read,omitempty"`
	Reviews                        []Review      `json:"reviews,omitempty"`
	Comments                       []Comment     `json:"comments,omitempty"`
	ActiveBotApprovals             []BotApproval `json:"active_bot_approvals,omitempty"`
	FixPushed                      bool          `json:"fix_pushed,omitempty"`
	RetryAttempted                 bool          `json:"retry_attempted,omitempty"`
	AutoReviewTokensDelta          int64         `json:"auto_review_tokens_delta,omitempty"`
	AutoReviewTurnsDelta           int           `json:"auto_review_turns_delta,omitempty"`
	AutoReviewSpendDeltaMicroCents int64         `json:"auto_review_spend_delta_micro_cents,omitempty"`
}

// Verdict is the pure deterministic output of Judge for one PR snapshot.
type Verdict struct {
	Next                 WatchState    `json:"next"`
	Outcome              string        `json:"outcome,omitempty"`
	Satisfied            bool          `json:"satisfied,omitempty"`
	FetchIgnored         bool          `json:"fetch_ignored,omitempty"`
	FixPushCapReached    bool          `json:"fix_push_cap_reached,omitempty"`
	HeadRetryCapReached  bool          `json:"head_retry_cap_reached,omitempty"`
	AutoReviewCapReached bool          `json:"auto_review_cap_reached,omitempty"`
	CanAutoFix           bool          `json:"can_auto_fix,omitempty"`
	CanAutoReview        bool          `json:"can_auto_review,omitempty"`
	RevokeBotApprovals   []BotApproval `json:"revoke_bot_approvals,omitempty"`
	ActionableComments   []Comment     `json:"actionable_comments,omitempty"`
}

// IsPlaceholderComment reports whether body is a transient bot status placeholder.
func IsPlaceholderComment(body string) bool {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return true
	}
	for _, marker := range placeholderMarkers {
		if strings.Contains(trimmed, marker) {
			return true
		}
	}
	head := trimmed
	if len(head) > 1000 {
		head = head[:1000]
	}
	for _, re := range placeholderPatterns {
		if re.MatchString(head) {
			return true
		}
	}
	return false
}

// FilterActionableComments drops empty and transient bot placeholder comments.
func FilterActionableComments(comments []Comment) []Comment {
	if len(comments) == 0 {
		return nil
	}
	out := make([]Comment, 0, len(comments))
	for _, c := range comments {
		if IsPlaceholderComment(c.Body) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// Rereview reports whether every standing change request targets an older commit.
func Rereview(head string, reviews []Review) bool {
	latest := make(map[string]Review, len(reviews))
	for _, r := range reviews {
		if r.State == ReviewApproved || r.State == ReviewChangesRequested {
			latest[r.Author] = r
		}
	}
	older := false
	for _, r := range latest {
		if r.State != ReviewChangesRequested {
			continue
		}
		if r.TargetSHA == "" || r.TargetSHA == head {
			return false
		}
		older = true
	}
	return older
}

// Judge evaluates prev against snap at now without mutating inputs or failing on fetch errors.
func Judge(prev WatchState, snap Snapshot, now time.Time, cfg Config) Verdict {
	c := cfg.normalized()
	if snap.FetchErr != nil || snap.Read == ReadFetchError {
		return Verdict{Next: cloneWatchState(prev), FetchIgnored: true}
	}

	next := cloneWatchState(prev)
	readStatus := snap.Read
	if readStatus == "" {
		readStatus = ReadFound
	}
	if readStatus != ReadFound {
		next.Seen.Misses++
		if (readStatus == ReadNotFound && !prev.Seen.Looked) || next.Seen.Misses >= c.MaxMisses {
			return Verdict{
				Next:    next,
				Outcome: "GitHub does not show this PR to the account, so it is no longer watched.",
			}
		}
		return Verdict{Next: next}
	}

	next.Seen.Misses = 0
	if snap.Merged || snap.Closed {
		if c.Event != EventClosed {
			return Verdict{Next: next, Satisfied: true}
		}
		outcome := "It was closed without merging."
		if snap.Merged {
			outcome = "It was merged."
		}
		return Verdict{Next: next, Outcome: outcome}
	}

	headChanged := snap.HeadSHA != "" && prev.Seen.Head != "" && snap.HeadSHA != prev.Seen.Head
	if headChanged {
		next.RetriesForHead = 0
	}
	if snap.FixPushed {
		next.ConsecutiveFixPushes++
	}
	if snap.RetryAttempted {
		next.RetriesForHead++
	}
	if snap.AutoReviewTokensDelta > 0 {
		next.AutoReviewTokens += snap.AutoReviewTokensDelta
	}
	if snap.AutoReviewTurnsDelta > 0 {
		next.AutoReviewTurns += snap.AutoReviewTurnsDelta
	}
	if snap.AutoReviewSpendDeltaMicroCents > 0 {
		next.AutoReviewSpendMicroCents += snap.AutoReviewSpendDeltaMicroCents
	}

	revoked, retained := reconcileBotApprovals(next.BotApprovals, snap.ActiveBotApprovals, snap.Reviews, snap.HeadSHA)
	next.BotApprovals = retained

	actionable := FilterActionableComments(snap.Comments)
	effectiveSnap := snap
	if len(snap.Comments) > 0 {
		effectiveSnap.Facts.OpenComments = len(actionable) > 0
	}
	if !effectiveSnap.Facts.Rereview && len(snap.Reviews) > 0 && snap.HeadSHA != "" {
		effectiveSnap.Facts.Rereview = Rereview(snap.HeadSHA, snap.Reviews)
	}

	fixCap := next.ConsecutiveFixPushes >= c.MaxFixPushes
	retryCap := next.RetriesForHead >= c.MaxRetriesPerHead
	reviewCap := (c.MaxAutoReviewTokens > 0 && next.AutoReviewTokens >= c.MaxAutoReviewTokens) ||
		(c.MaxAutoReviewTurns > 0 && next.AutoReviewTurns >= c.MaxAutoReviewTurns)

	if fixCap && next.StoppedReason == "" {
		next.StoppedReason = fmt.Sprintf("reached max_fix_pushes=%d", c.MaxFixPushes)
	} else if retryCap && next.StoppedReason == "" {
		next.StoppedReason = fmt.Sprintf("reached max_retries_per_head=%d", c.MaxRetriesPerHead)
	} else if reviewCap && next.StoppedReason == "" {
		next.StoppedReason = "reached auto_review token/turn cap"
	}

	verdict := Verdict{
		Next:                 next,
		FixPushCapReached:    fixCap,
		HeadRetryCapReached:  retryCap,
		AutoReviewCapReached: reviewCap,
		CanAutoFix:           !fixCap && !retryCap,
		CanAutoReview:        !reviewCap,
		RevokeBotApprovals:   revoked,
		ActionableComments:   actionable,
	}

	next.Seen.NoChecks, next.Seen.NoChecksAt = "", time.Time{}
	if effectiveSnap.CI == CINone && effectiveSnap.HeadSHA != "" {
		next.Seen.NoChecks, next.Seen.NoChecksAt = effectiveSnap.HeadSHA, now
		if prev.Seen.NoChecks == effectiveSnap.HeadSHA {
			next.Seen.NoChecksAt = prev.Seen.NoChecksAt
		}
		if c.Event == EventCIFinished && prev.Seen.NoChecks == effectiveSnap.HeadSHA && now.Sub(prev.Seen.NoChecksAt) >= c.NoChecksGrace {
			if ciReported(prev.Seen, effectiveSnap) {
				verdict.Next = next
				return verdict
			}
			next.Seen.ReportedCI = ciResult(effectiveSnap)
			verdict.Next = next
			verdict.Outcome = "No CI checks ran on the latest commit, so there is no CI to wait for."
			return verdict
		}
	}

	if c.Event == EventNeedsUser {
		adj := effectiveSnap
		if adj.CI == CINone && now.Sub(next.Seen.NoChecksAt) < c.NoChecksGrace {
			adj.CI = ""
		}
		var outcome string
		outcome, next.Seen.Needs = attend(prev.Seen.Needs, adj, now, c)
		if outcome != "" {
			if !prev.Seen.Looked || headChanged {
				next.Seen.Head = effectiveSnap.HeadSHA
			}
			next.Seen.Looked = true
			verdict.Next = next
			verdict.Outcome = outcome
			return verdict
		}
	}

	if outcome := happened(c, prev.Seen, effectiveSnap); outcome != "" {
		if c.Event == EventCIFinished {
			next.Seen.ReportedCI = ciResult(effectiveSnap)
		}
		if effectiveSnap.HeadSHA != "" {
			next.Seen.Head = effectiveSnap.HeadSHA
		}
		next.Seen.Looked = true
		verdict.Next = next
		verdict.Outcome = outcome
		return verdict
	}

	if !prev.Seen.Looked || headChanged {
		next.Seen.Head = effectiveSnap.HeadSHA
	}
	next.Seen.Looked = true
	next.Seen.ReviewRequest = effectiveSnap.ReviewRequestID
	if effectiveSnap.ThreadsRead && effectiveSnap.Threads.Open() > 0 {
		next.Seen.SawOpen = true
	}
	if effectiveSnap.ThreadsRead && !effectiveSnap.Threads.Partial {
		next.Seen.ThreadsFor, next.Seen.ThreadsAt = effectiveSnap.UpdatedAt, now
	}
	verdict.Next = next
	return verdict
}

func cloneWatchState(in WatchState) WatchState {
	out := in
	if len(in.BotApprovals) > 0 {
		out.BotApprovals = append([]BotApproval(nil), in.BotApprovals...)
	}
	return out
}

func reconcileBotApprovals(
	prev []BotApproval,
	live []BotApproval,
	reviews []Review,
	headSHA string,
) (revoked []BotApproval, retained []BotApproval) {
	merged := make([]BotApproval, 0, len(prev)+len(live)+len(reviews))
	seen := make(map[string]struct{}, len(prev)+len(live)+len(reviews))
	add := func(a BotApproval) {
		key := a.ReviewID + "|" + strings.ToLower(a.Author) + "|" + a.HeadSHA
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		merged = append(merged, a)
	}
	for _, a := range prev {
		add(a)
	}
	for _, a := range live {
		add(a)
	}
	for _, r := range reviews {
		if r.IsBot && r.State == ReviewApproved {
			add(BotApproval{ReviewID: r.ReviewID, Author: r.Author, HeadSHA: r.TargetSHA})
		}
	}
	for _, a := range merged {
		if headSHA != "" && a.HeadSHA != "" && a.HeadSHA != headSHA {
			revoked = append(revoked, a)
			continue
		}
		retained = append(retained, a)
	}
	return revoked, retained
}

func ciResult(snap Snapshot) string {
	return snap.HeadSHA + ":" + snap.CI + ":" + snap.CIRun
}

func ciReported(before Seen, snap Snapshot) bool {
	if snap.CIRun == "" {
		return strings.HasPrefix(before.ReportedCI, ciResult(snap))
	}
	return before.ReportedCI == ciResult(snap)
}

func happened(cfg Config, before Seen, snap Snapshot) string {
	switch cfg.Event {
	case EventReviewRequested:
		if before.Looked && snap.ReviewRequestID != "" && snap.ReviewRequestID != before.ReviewRequest {
			return "The user's review is requested."
		}
	case EventNewCommits:
		if before.Looked && snap.HeadSHA != "" && snap.HeadSHA != before.Head {
			short := snap.HeadSHA
			if len(short) > 10 {
				short = short[:10]
			}
			return fmt.Sprintf("New commits were pushed; the latest is %s.", short)
		}
	case EventCIFinished:
		if ciReported(before, snap) {
			return ""
		}
		switch snap.CI {
		case CIPassed:
			return "CI finished and passed."
		case CIFailed:
			return "CI finished and failed."
		}
	case EventAddressed:
		if before.Looked && snap.ReviewRequestID != "" && snap.ReviewRequestID != before.ReviewRequest {
			return "The user's review was requested again."
		}
		if before.SawOpen && snap.ThreadsRead && !snap.Threads.Partial && snap.Threads.Mine > 0 && snap.Threads.Open() == 0 {
			var how []string
			for _, part := range []struct {
				count int
				text  string
			}{{snap.Threads.Resolved, "resolved"}, {snap.Threads.Replied, "replied to"}, {snap.Threads.Outdated, "outdated"}} {
				if part.count > 0 {
					how = append(how, fmt.Sprintf("%d %s", part.count, part.text))
				}
			}
			outcome := fmt.Sprintf("Every review comment of the user is answered (%s).", strings.Join(how, ", "))
			if snap.Threads.Total > cfg.ThreadsPerPage {
				outcome += fmt.Sprintf(
					" The PR has %d review threads, read in several requests: check that each comment is still answered.",
					snap.Threads.Total,
				)
			}
			return outcome
		}
	}
	return ""
}

func (a *Attention) setReady(snap Snapshot, now time.Time) {
	f, was := snap.Facts, a.Ready
	a.Ready = ""
	if kind, _ := detectProblem(snap); kind != "" || f.Draft {
		a.ReadyFor, a.ReadyAt = "", time.Time{}
		return
	}
	if f.Queued || f.CommentsUnread || (snap.CI != CIPassed && snap.CI != CINone) {
		return
	}
	switch {
	case f.Review == ReviewRequired || f.Review == ReviewChangesRequested:
		if !f.Worker.Busy {
			a.Ready = ReadyReview
		}
	case f.Merge == MergeMergeable:
		a.Ready = ReadyMerge
	case f.Merge != MergeBehind && f.Merge != MergeBlocked && was == ReadyMerge && a.ReadyFor == readyKey(ReadyMerge, snap):
		a.Ready = ReadyMerge
	}
	if key := readyKey(a.Ready, snap); a.Ready != "" && a.ReadyFor != key {
		a.ReadyFor, a.ReadyAt = key, now
	}
}

func readyKey(r Readiness, snap Snapshot) string {
	return string(r) + ":" + snap.HeadSHA
}

func attend(before Attention, snap Snapshot, now time.Time, cfg Config) (string, Attention) {
	f, after := snap.Facts, before
	if after.Since.IsZero() || after.Head != snap.HeadSHA || (f.Worker.Busy && !after.Busy) {
		after.Since = now
	}
	after.Head, after.Busy = snap.HeadSHA, f.Worker.Busy
	switch {
	case f.Worker.Fixing:
		after.Worked, after.Left = true, time.Time{}
		if after.Told == toldLeft {
			after.Told = ""
		}
	case after.Worked && after.Left.IsZero():
		after.Left = now
	}
	after.setReady(snap, now)
	if f.Draft && !strings.HasPrefix(after.Told, toldStuck) {
		after.Told = ""
	}
	if kind, text := detectProblem(snap); kind != "" {
		return attendProblem(after, snap, kind, text, now, cfg)
	}
	if f.CommentsUnread {
		return "", after
	}
	if after.Problem != "" {
		after.Problem, after.ProblemSince, after.Since = "", time.Time{}, now
	}
	if f.Draft || f.Queued || (snap.CI != CIPassed && snap.CI != CINone) {
		return "", after
	}
	checks := "its checks passed"
	if snap.CI == CINone {
		checks = "it has no checks"
	}
	unsure := ""
	if f.CommentsPartial {
		unsure = " Not all of its review comments could be read, so check for open ones first."
	}
	switch {
	case f.Review == ReviewRequired || f.Review == ReviewChangesRequested:
		key := toldReview + ":" + snap.HeadSHA
		if f.Worker.Busy || after.Told == key {
			return "", after
		}
		after.Told = key
		if f.Review == ReviewChangesRequested {
			return "It is ready for another review: " + checks + " and the requested changes were answered with new commits." + unsure, after
		}
		return "It is ready for review: " + checks + " and it needs a person's approval." + unsure, after
	case f.Merge == MergeMergeable:
		key := toldMerge + ":" + snap.HeadSHA
		if after.Told == key {
			return "", after
		}
		after.Told = key
		if f.Review == ReviewApproved {
			checks += ", it is approved"
		}
		return "It is ready to merge: " + checks + " and nothing blocks it." + unsure, after
	case f.Merge == MergeBehind:
		key := toldUpdate + ":" + snap.HeadSHA
		if f.Worker.Busy || after.Told == key {
			return "", after
		}
		after.Told = key
		if f.Review == ReviewApproved {
			checks += ", it is approved"
		}
		return "It is ready except that its branch is behind the base branch: " + checks +
			" and only an update of the branch is missing before it can merge." + unsure, after
	}
	return "", after
}

func attendProblem(after Attention, snap Snapshot, kind, text string, now time.Time, cfg Config) (string, Attention) {
	f := snap.Facts
	answer := f.OpenComments || (f.Review == ReviewChangesRequested && !f.Rereview)
	if strings.HasPrefix(after.Told, toldMerge) || strings.HasPrefix(after.Told, toldUpdate) ||
		(strings.HasPrefix(after.Told, toldReview) && answer) {
		after.Told = ""
	}
	key := kind + ":" + snap.HeadSHA
	if after.Problem != "" && after.Problem != key {
		after.Since = now
	}
	if after.Problem != key || f.Worker.Busy {
		after.Problem, after.ProblemSince = key, now
	}
	if !after.Worked || after.Told == toldStuck+key {
		return "", after
	}
	if !f.Worker.Fixing {
		if after.Told == toldLeft || now.Sub(after.Left) < cfg.ReleaseGrace {
			return "", after
		}
		after.Told = toldLeft
		return "It is stuck: " + text + ", and no worker is on it any more.", after
	}
	if f.Worker.Busy || now.Sub(after.ProblemSince) < cfg.StuckAfter ||
		f.Worker.BlockedAt.After(after.Since) || now.Before(f.Worker.WaitingUntil) {
		return "", after
	}
	after.Told = toldStuck + key
	return fmt.Sprintf("It looks stuck: %s, and its worker has done nothing about it for %d minutes.",
		text, int(cfg.StuckAfter/time.Minute)), after
}

func detectProblem(snap Snapshot) (kind, text string) {
	f := snap.Facts
	switch {
	case f.Merge == MergeConflicting:
		return "conflict", "it has merge conflicts"
	case snap.CI == CIFailed:
		return "ci", "its checks fail"
	case f.Review == ReviewChangesRequested && !f.Rereview:
		return "changes", "a reviewer asked for changes"
	case f.OpenComments:
		return "comments", "review comments are still open"
	case f.Merge == MergeBlocked && snap.CI == CIPassed &&
		f.Review != ReviewRequired && f.Review != ReviewChangesRequested && !f.Draft && !f.Queued:
		return "blocked", "GitHub still blocks the merge although its checks passed"
	}
	return "", ""
}

// Record mirrors one row in the control.db pr_watches table.
type Record struct {
	ID                        string     `json:"id"`
	FactoryID                 string     `json:"factory_id"`
	BlueprintRunID            string     `json:"blueprint_run_id,omitempty"`
	Repo                      string     `json:"repo"`
	PRNumber                  int        `json:"pr_number"`
	HeadSHA                   string     `json:"head_sha"`
	AttentionKey              string     `json:"attention_key,omitempty"`
	ConsecutiveFixPushes      int        `json:"consecutive_fix_pushes"`
	RetriesForHead            int        `json:"retries_for_head"`
	AutoReviewSpendMicroCents int64      `json:"auto_review_spend_micro_cents"`
	FirstSeenAtMS             int64      `json:"first_seen_at_ms"`
	LastCheckedAtMS           int64      `json:"last_checked_at_ms"`
	State                     WatchState `json:"state"`
}

// Repository persists PR watch states in control.db via the Single-Writer store.
type Repository struct {
	st *store.Store
}

// NewRepository constructs a PR watch persistence helper backed by control.db.
func NewRepository(st *store.Store) *Repository {
	return &Repository{st: st}
}

// Get loads one PR watch record by factory, repository, and pull request number.
func (r *Repository) Get(ctx context.Context, factoryID, repo string, prNumber int) (Record, error) {
	if r == nil || r.st == nil {
		return Record{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	var rec Record
	err := r.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var runID, attKey sql.NullString
		var stateJSON string
		qErr := tx.QueryRowContext(
			rctx,
			`SELECT id, factory_id, blueprint_run_id, repo, pr_number, head_sha, attention_key,
			        consecutive_fix_pushes, retries_for_head, auto_review_spend_micro_cents,
			        first_seen_at_ms, last_checked_at_ms, json(state_jsonb)
			 FROM pr_watches
			 WHERE factory_id = ? AND repo = ? AND pr_number = ?`,
			factoryID, repo, prNumber,
		).Scan(
			&rec.ID, &rec.FactoryID, &runID, &rec.Repo, &rec.PRNumber, &rec.HeadSHA, &attKey,
			&rec.ConsecutiveFixPushes, &rec.RetriesForHead, &rec.AutoReviewSpendMicroCents,
			&rec.FirstSeenAtMS, &rec.LastCheckedAtMS, &stateJSON,
		)
		if errors.Is(qErr, sql.ErrNoRows) {
			return store.ErrNotFound
		}
		if qErr != nil {
			return qErr
		}
		rec.BlueprintRunID = runID.String
		rec.AttentionKey = attKey.String
		if strings.TrimSpace(stateJSON) != "" && stateJSON != "{}" {
			if err := json.Unmarshal([]byte(stateJSON), &rec.State); err != nil {
				return fmt.Errorf("decode pr_watches state: %w", err)
			}
		}
		return nil
	})
	return rec, err
}

// List returns PR watch records for factoryID, or all watches when factoryID is empty.
func (r *Repository) List(ctx context.Context, factoryID string) ([]Record, error) {
	if r == nil || r.st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	var out []Record
	err := r.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		var rows *sql.Rows
		var qErr error
		if strings.TrimSpace(factoryID) == "" {
			rows, qErr = tx.QueryContext(
				rctx,
				`SELECT id, factory_id, blueprint_run_id, repo, pr_number, head_sha, attention_key,
				        consecutive_fix_pushes, retries_for_head, auto_review_spend_micro_cents,
				        first_seen_at_ms, last_checked_at_ms, json(state_jsonb)
				 FROM pr_watches ORDER BY last_checked_at_ms DESC, id ASC`,
			)
		} else {
			rows, qErr = tx.QueryContext(
				rctx,
				`SELECT id, factory_id, blueprint_run_id, repo, pr_number, head_sha, attention_key,
				        consecutive_fix_pushes, retries_for_head, auto_review_spend_micro_cents,
				        first_seen_at_ms, last_checked_at_ms, json(state_jsonb)
				 FROM pr_watches WHERE factory_id = ? ORDER BY last_checked_at_ms DESC, id ASC`,
				factoryID,
			)
		}
		if qErr != nil {
			return qErr
		}
		defer rows.Close()
		for rows.Next() {
			var rec Record
			var runID, attKey sql.NullString
			var stateJSON string
			if err := rows.Scan(
				&rec.ID, &rec.FactoryID, &runID, &rec.Repo, &rec.PRNumber, &rec.HeadSHA, &attKey,
				&rec.ConsecutiveFixPushes, &rec.RetriesForHead, &rec.AutoReviewSpendMicroCents,
				&rec.FirstSeenAtMS, &rec.LastCheckedAtMS, &stateJSON,
			); err != nil {
				return err
			}
			rec.BlueprintRunID = runID.String
			rec.AttentionKey = attKey.String
			if strings.TrimSpace(stateJSON) != "" && stateJSON != "{}" {
				if err := json.Unmarshal([]byte(stateJSON), &rec.State); err != nil {
					return fmt.Errorf("decode pr_watches state: %w", err)
				}
			}
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// Upsert writes or updates a PR watch record atomically inside control.db.
func (r *Repository) Upsert(ctx context.Context, rec Record) (Record, error) {
	if r == nil || r.st == nil {
		return Record{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(rec.FactoryID) == "" || strings.TrimSpace(rec.Repo) == "" || rec.PRNumber <= 0 {
		return Record{}, fmt.Errorf("%w: factory_id, repo, and pr_number > 0 are required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(rec.ID) == "" {
		rec.ID = model.NewUUIDv7()
	}
	nowMS := model.NowMS()
	if rec.FirstSeenAtMS <= 0 {
		rec.FirstSeenAtMS = nowMS
	}
	if rec.LastCheckedAtMS <= 0 {
		rec.LastCheckedAtMS = nowMS
	}
	if rec.AttentionKey == "" {
		rec.AttentionKey = rec.State.Seen.Needs.Told
	}
	rawState, err := json.Marshal(rec.State)
	if err != nil {
		return Record{}, fmt.Errorf("encode pr_watches state: %w", err)
	}
	err = r.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, execErr := tx.ExecContext(
			wctx,
			`INSERT INTO pr_watches (
			     id, factory_id, blueprint_run_id, repo, pr_number, head_sha, attention_key,
			     consecutive_fix_pushes, retries_for_head, auto_review_spend_micro_cents,
			     first_seen_at_ms, last_checked_at_ms, state_jsonb
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, jsonb(?))
			 ON CONFLICT(factory_id, repo, pr_number) DO UPDATE SET
			     blueprint_run_id = COALESCE(excluded.blueprint_run_id, pr_watches.blueprint_run_id),
			     head_sha = excluded.head_sha,
			     attention_key = excluded.attention_key,
			     consecutive_fix_pushes = excluded.consecutive_fix_pushes,
			     retries_for_head = excluded.retries_for_head,
			     auto_review_spend_micro_cents = excluded.auto_review_spend_micro_cents,
			     last_checked_at_ms = excluded.last_checked_at_ms,
			     state_jsonb = excluded.state_jsonb`,
			rec.ID, rec.FactoryID, nullStr(rec.BlueprintRunID), rec.Repo, rec.PRNumber, rec.HeadSHA,
			nullStr(rec.AttentionKey), rec.ConsecutiveFixPushes, rec.RetriesForHead,
			rec.AutoReviewSpendMicroCents, rec.FirstSeenAtMS, rec.LastCheckedAtMS, string(rawState),
		)
		return execErr
	})
	return rec, err
}

// Delete removes one PR watch record from control.db.
func (r *Repository) Delete(ctx context.Context, factoryID, repo string, prNumber int) error {
	if r == nil || r.st == nil {
		return fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	return r.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`DELETE FROM pr_watches WHERE factory_id = ? AND repo = ? AND pr_number = ?`,
			factoryID, repo, prNumber,
		)
		return err
	})
}

// Sync loads persisted state, runs Judge, and persists updates unless fetch failed.
func (r *Repository) Sync(
	ctx context.Context,
	factoryID, blueprintRunID, repo string,
	prNumber int,
	snap Snapshot,
	now time.Time,
	cfg Config,
) (Record, Verdict, error) {
	existing, err := r.Get(ctx, factoryID, repo, prNumber)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return Record{}, Verdict{}, err
	}
	prev := existing.State
	verdict := Judge(prev, snap, now, cfg)
	if verdict.FetchIgnored {
		return existing, verdict, nil
	}
	nowMS := now.UTC().UnixMilli()
	if now.IsZero() {
		nowMS = model.NowMS()
	}
	rec := Record{
		ID:                        existing.ID,
		FactoryID:                 factoryID,
		BlueprintRunID:            firstNonEmpty(blueprintRunID, existing.BlueprintRunID),
		Repo:                      repo,
		PRNumber:                  prNumber,
		HeadSHA:                   firstNonEmpty(snap.HeadSHA, verdict.Next.Seen.Head, existing.HeadSHA),
		AttentionKey:              verdict.Next.Seen.Needs.Told,
		ConsecutiveFixPushes:      verdict.Next.ConsecutiveFixPushes,
		RetriesForHead:            verdict.Next.RetriesForHead,
		AutoReviewSpendMicroCents: verdict.Next.AutoReviewSpendMicroCents,
		FirstSeenAtMS:             existing.FirstSeenAtMS,
		LastCheckedAtMS:           nowMS,
		State:                     verdict.Next,
	}
	saved, err := r.Upsert(ctx, rec)
	if err != nil {
		return Record{}, Verdict{}, err
	}
	return saved, verdict, nil
}

func nullStr(s string) sql.NullString {
	if strings.TrimSpace(s) == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
