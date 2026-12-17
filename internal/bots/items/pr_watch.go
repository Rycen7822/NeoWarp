package items

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

const (
	// PRWatchMaxCICycles caps automatic CI/conflict fix cycles without human input.
	PRWatchMaxCICycles = 3
	// PRWatchMaxCommentWakes caps consecutive comment-only wakes with no new push/CI.
	PRWatchMaxCommentWakes = 10
	// PRWatchInactivityCutoff pauses/drops stale PR watches 3 days after last human activity.
	PRWatchInactivityCutoff = 72 * time.Hour
)

// PRWatchEventKind enumerates pull request events evaluated by PR Watch policy.
type PRWatchEventKind string

const (
	PREventCIFailed      PRWatchEventKind = "ci_failed"
	PREventCIPassed      PRWatchEventKind = "ci_passed"
	PREventPRConflicted  PRWatchEventKind = "pr_conflicted"
	PREventPRMerged      PRWatchEventKind = "pr_merged"
	PREventPRClosed      PRWatchEventKind = "pr_closed"
	PREventPRPushed      PRWatchEventKind = "pr_pushed"
	PREventPRReady       PRWatchEventKind = "pr_ready"
	PREventReview        PRWatchEventKind = "review"
	PREventReviewComment PRWatchEventKind = "review_comment"
	PREventComment       PRWatchEventKind = "comment"
)

// PRWatchPauseReason classifies why a PR watch stopped automatically waking.
type PRWatchPauseReason string

const (
	PRPauseCIConflictCap PRWatchPauseReason = "ci_conflict_cap"
	PRPauseCommentCap    PRWatchPauseReason = "comment_cap"
	PRPauseHumanTakeover PRWatchPauseReason = "human_takeover"
	PRPauseManualStop    PRWatchPauseReason = "manual_stop"
	PRPauseItemClosed    PRWatchPauseReason = "item_closed"
	PRPauseMerged        PRWatchPauseReason = "merged"
	PRPauseClosed        PRWatchPauseReason = "closed"
)

// PRWatchRecord holds persistent and runtime policy state for one watched PR.
type PRWatchRecord struct {
	ID            string
	BotID         string
	ItemUID       string
	RepoSlug      string
	PRNumber      int
	DispatchID    string
	Status        string
	PausedReason  PRWatchPauseReason
	CIRounds      int
	CommentCount  int
	HumanTakeover bool
	LastHeadSHA   string
	AwaitingPush  bool
	Draft         *bool
	HumanAt       time.Time
	LastEventAt   time.Time
	ExpiresAt     *time.Time
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// PRSubject returns canonical "owner/repo#N".
func (w PRWatchRecord) PRSubject() string {
	return fmt.Sprintf("%s#%d", w.RepoSlug, w.PRNumber)
}

// IsTerminal reports whether the PR watch ended due to PR merge or close.
func (w PRWatchRecord) IsTerminal() bool {
	return w.Status == "completed" || w.PausedReason == PRPauseMerged || w.PausedReason == PRPauseClosed
}

// PRWatchEvent describes one incoming PR event observed via local `gh` polling.
type PRWatchEvent struct {
	Event      PRWatchEventKind
	Actor      string
	PRHeadSHA  string
	OccurredAt time.Time
}

// PRWatchSettings configures bot author classification overrides.
type PRWatchSettings struct {
	BotAuthorOverrides []string
}

// PRWatchDecision is the pure policy result of evaluating one PR watch event.
type PRWatchDecision struct {
	Kind           string
	Reason         string
	MarkTerminal   string
	HandOffMessage string
	Next           PRWatchRecord
	Changed        bool
}

var defaultReviewBotActors = map[string]struct{}{
	"github-actions":     {},
	"dependabot":         {},
	"renovate":           {},
	"coderabbitai":       {},
	"copilot":            {},
	"codecov":            {},
	"sonarcloud":         {},
	"vercel":             {},
	"netlify":            {},
	"linear":             {},
	"graphite-app":       {},
	"greptile-apps":      {},
	"ellipsis-dev":       {},
	"sourcery-ai":        {},
	"qodo-merge-pro":     {},
	"gemini-code-assist": {},
}

// IsBotReviewAuthor reports whether actor is an automated review/CI bot.
func IsBotReviewAuthor(actor string, overrides []string) bool {
	clean := strings.ToLower(strings.TrimSpace(actor))
	if clean == "" {
		return false
	}
	for _, ov := range overrides {
		if strings.EqualFold(strings.TrimSpace(ov), clean) {
			return true
		}
	}
	if strings.HasSuffix(clean, "[bot]") || strings.HasSuffix(clean, "-bot") {
		return true
	}
	_, known := defaultReviewBotActors[clean]
	return known
}

// PreDraftRejection runs cheap admission checks BEFORE invoking `gh api`, so
// review-bot comments, stale/paused watches, duplicate pushes, and pr_ready
// arming never make unnecessary GitHub CLI calls.
func PreDraftRejection(
	watch PRWatchRecord,
	ev PRWatchEvent,
	settings PRWatchSettings,
	isSingleOwner bool,
	now time.Time,
) *PRWatchDecision {
	if watch.IsTerminal() {
		return &PRWatchDecision{Kind: "drop", Reason: "already_terminal", Next: watch}
	}
	stale := !watch.HumanAt.IsZero() && now.Sub(watch.HumanAt) > PRWatchInactivityCutoff
	if ev.Event == PREventPRMerged || ev.Event == PREventPRClosed {
		term := "closed"
		if ev.Event == PREventPRMerged {
			term = "merged"
		}
		if watch.PausedReason != "" || watch.Status == "paused" {
			next := markWatchTerminal(watch, term, now)
			return &PRWatchDecision{Kind: "drop", Reason: "already_paused", MarkTerminal: term, Next: next, Changed: true}
		}
		if !isSingleOwner || stale {
			reason := "inactive_cutoff"
			if !isSingleOwner {
				reason = "not_owner"
			}
			next := markWatchTerminal(watch, term, now)
			return &PRWatchDecision{Kind: "drop", Reason: reason, MarkTerminal: term, Next: next, Changed: true}
		}
		if ev.Event == PREventPRMerged {
			next := markWatchTerminal(watch, term, now)
			if ev.OccurredAt.After(next.LastEventAt) {
				next.LastEventAt = ev.OccurredAt
			}
			return &PRWatchDecision{Kind: "wake", Reason: "pr_merged", MarkTerminal: term, Next: next, Changed: true}
		}
		return nil
	}

	if watch.PausedReason != "" || watch.Status == "paused" || !isSingleOwner {
		reason := "not_owner"
		if watch.PausedReason != "" || watch.Status == "paused" {
			reason = "already_paused"
		}
		return &PRWatchDecision{Kind: "drop", Reason: reason, Next: watch}
	}
	if !watch.LastEventAt.IsZero() && ev.OccurredAt.Before(watch.LastEventAt) {
		return &PRWatchDecision{Kind: "drop", Reason: "stale_event", Next: watch}
	}
	if ev.Event == PREventPRReady {
		next := watch
		changed := next.CommentCount != 0 || next.Draft == nil || *next.Draft
		f := false
		next.Draft = &f
		next.CommentCount = 0
		if ev.OccurredAt.After(next.LastEventAt) {
			next.LastEventAt = ev.OccurredAt
		}
		next.UpdatedAt = now.UTC()
		return &PRWatchDecision{Kind: "drop", Reason: "pr_ready_armed", Next: next, Changed: changed}
	}
	if isPRCommentEvent(ev.Event) && IsBotReviewAuthor(ev.Actor, settings.BotAuthorOverrides) {
		return &PRWatchDecision{Kind: "drop", Reason: "review_bot", Next: watch}
	}
	if stale && ev.Event != PREventPRPushed {
		return &PRWatchDecision{Kind: "drop", Reason: "inactive_cutoff", Next: watch}
	}
	if ev.Event == PREventPRPushed && ev.PRHeadSHA != "" && strings.EqualFold(watch.LastHeadSHA, ev.PRHeadSHA) {
		return &PRWatchDecision{Kind: "drop", Reason: "push_already_recorded", Next: watch}
	}
	return nil
}

// EvaluatePRWatchEvent applies Draft fail-closed, human-takeover detection,
// 3 CI/conflict cycle cap, and 10 comment-only wake cap.
func EvaluatePRWatchEvent(
	watch PRWatchRecord,
	ev PRWatchEvent,
	prIsDraft *bool,
	settings PRWatchSettings,
	isSingleOwner bool,
	now time.Time,
) PRWatchDecision {
	if pre := PreDraftRejection(watch, ev, settings, isSingleOwner, now); pre != nil {
		return *pre
	}

	next := watch
	next.UpdatedAt = now.UTC()
	if ev.OccurredAt.After(next.LastEventAt) {
		next.LastEventAt = ev.OccurredAt
	}

	if ev.Event == PREventPRClosed {
		termNext := markWatchTerminal(next, "closed", now)
		if prIsDraft == nil || *prIsDraft {
			reason := "draft_unknown"
			if prIsDraft != nil && *prIsDraft {
				reason = "draft_pr"
			}
			return PRWatchDecision{Kind: "drop", Reason: reason, MarkTerminal: "closed", Next: termNext, Changed: true}
		}
		return PRWatchDecision{Kind: "wake", Reason: "pr_closed", MarkTerminal: "closed", Next: termNext, Changed: true}
	}

	if prIsDraft == nil || *prIsDraft {
		if prIsDraft != nil && *prIsDraft {
			t := true
			changed := next.Draft == nil || !*next.Draft
			next.Draft = &t
			return PRWatchDecision{Kind: "drop", Reason: "draft_pr", Next: next, Changed: changed}
		}
		return PRWatchDecision{Kind: "drop", Reason: "draft_unknown", Next: watch}
	}
	f := false
	next.Draft = &f

	sha := strings.TrimSpace(ev.PRHeadSHA)
	shaChanged := sha != "" && next.LastHeadSHA != "" && !strings.EqualFold(sha, next.LastHeadSHA)
	if (ev.Event == PREventPRPushed || shaChanged) && !next.AwaitingPush {
		if sha != "" {
			next.LastHeadSHA = sha
		}
		next.HumanTakeover = true
		return pauseWatchDecision(next, PRPauseHumanTakeover)
	}

	if sha != "" && (shaChanged || next.LastHeadSHA == "" || ev.Event == PREventPRPushed) {
		next.LastHeadSHA = sha
		next.AwaitingPush = false
		if shaChanged {
			next.CommentCount = 0
		}
	}

	if ev.Event == PREventPRPushed {
		next.LastHeadSHA = sha
		next.AwaitingPush = false
		next.CommentCount = 0
		return PRWatchDecision{Kind: "drop", Reason: "bot_push_recorded", Next: next, Changed: true}
	}

	if isPRCommentEvent(ev.Event) {
		if next.CommentCount >= PRWatchMaxCommentWakes {
			return pauseWatchDecision(next, PRPauseCommentCap)
		}
		next.CommentCount++
		next.AwaitingPush = true
		return PRWatchDecision{Kind: "wake", Reason: string(ev.Event), Next: next, Changed: true}
	}

	if ev.Event == PREventCIFailed || ev.Event == PREventPRConflicted {
		if next.CIRounds >= PRWatchMaxCICycles {
			next.CommentCount = 0
			return pauseWatchDecision(next, PRPauseCIConflictCap)
		}
		next.CIRounds++
		next.CommentCount = 0
		next.AwaitingPush = true
		return PRWatchDecision{Kind: "wake", Reason: string(ev.Event), Next: next, Changed: true}
	}

	next.CIRounds = 0
	next.CommentCount = 0
	next.AwaitingPush = false
	return PRWatchDecision{Kind: "wake", Reason: string(ev.Event), Next: next, Changed: true}
}

type prWatchRuntimeState struct {
	awaitingPush bool
	draft        *bool
	pausedReason PRWatchPauseReason
	humanAt      time.Time
	lastEventAt  time.Time
}

// PRWatchStore persists bot_pr_watches rows and runs pre-Draft gated event evaluation.
type PRWatchStore struct {
	db      *sql.DB
	fetcher PRStateFetcher
	nowFn   func() time.Time

	mu      sync.Mutex
	runtime map[string]prWatchRuntimeState
}

// NewPRWatchStore creates a PRWatchStore backed by bot_pr_watches.
func NewPRWatchStore(db *sql.DB, fetcher PRStateFetcher, nowFn func() time.Time) *PRWatchStore {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &PRWatchStore{
		db:      db,
		fetcher: fetcher,
		nowFn:   nowFn,
		runtime: make(map[string]prWatchRuntimeState),
	}
}

// Register creates a new bot_pr_watches record.
func (s *PRWatchStore) Register(ctx context.Context, botID, itemUID, prRef, dispatchID, headSHA string) (PRWatchRecord, error) {
	_, repo, num, ok := ParsePRRef(prRef)
	if !ok {
		return PRWatchRecord{}, fmt.Errorf("%w: invalid PR ref %q", ErrInvalidArgument, prRef)
	}
	now := s.nowFn().UTC()
	ts := now.Format(tsFormat)
	exp := now.Add(PRWatchInactivityCutoff)
	expStr := exp.Format(tsFormat)
	id := newUID("prw")

	var itemArg, dispArg any
	if strings.TrimSpace(itemUID) != "" {
		itemArg = itemUID
	}
	if strings.TrimSpace(dispatchID) != "" {
		dispArg = dispatchID
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO bot_pr_watches (
			id, bot_id, item_uid, repo_slug, pr_number, dispatch_id, status,
			ci_rounds, comment_count, human_takeover, last_head_sha, expires_at,
			created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, 'watching', 0, 0, 0, ?, ?, ?, ?)`,
		id, botID, itemArg, repo, num, dispArg, strings.TrimSpace(headSHA), expStr, ts, ts,
	); err != nil {
		return PRWatchRecord{}, err
	}
	s.runtime[id] = prWatchRuntimeState{humanAt: now}
	return s.getLocked(ctx, id)
}

// Get loads one PR watch by ID.
func (s *PRWatchStore) Get(ctx context.Context, watchID string) (PRWatchRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.getLocked(ctx, watchID)
}

// SetAwaitingPush marks whether the watch expects a bot push on the next commit.
func (s *PRWatchStore) SetAwaitingPush(watchID string, awaiting bool) {
	s.mu.Lock()
	rt := s.runtime[watchID]
	rt.awaitingPush = awaiting
	s.runtime[watchID] = rt
	s.mu.Unlock()
}

// Resume clears safety pause counters after human input and extends the 3-day cutoff.
func (s *PRWatchStore) Resume(ctx context.Context, watchID string) (PRWatchRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, err := s.getLocked(ctx, watchID)
	if err != nil {
		return PRWatchRecord{}, err
	}
	if w.IsTerminal() {
		return w, nil
	}
	now := s.nowFn().UTC()
	exp := now.Add(PRWatchInactivityCutoff)
	if _, err := s.db.ExecContext(ctx, `
		UPDATE bot_pr_watches
		SET status = 'watching', ci_rounds = 0, comment_count = 0, human_takeover = 0,
		    expires_at = ?, updated_at = ?
		WHERE id = ?`,
		exp.Format(tsFormat), now.Format(tsFormat), watchID,
	); err != nil {
		return PRWatchRecord{}, err
	}
	rt := s.runtime[watchID]
	rt.pausedReason = ""
	rt.awaitingPush = false
	rt.humanAt = now
	s.runtime[watchID] = rt
	return s.getLocked(ctx, watchID)
}

// ProcessEvent runs PreDraftRejection first (avoiding `gh api` on rejected events),
// fetches authoritative draft state via fetcher only when needed, applies
// EvaluatePRWatchEvent, and persists state changes to bot_pr_watches.
func (s *PRWatchStore) ProcessEvent(
	ctx context.Context,
	watchID string,
	ev PRWatchEvent,
	settings PRWatchSettings,
	isSingleOwner bool,
) (PRWatchDecision, error) {
	s.mu.Lock()
	watch, err := s.getLocked(ctx, watchID)
	s.mu.Unlock()
	if err != nil {
		return PRWatchDecision{}, err
	}
	now := s.nowFn().UTC()
	if ev.OccurredAt.IsZero() {
		ev.OccurredAt = now
	}

	if pre := PreDraftRejection(watch, ev, settings, isSingleOwner, now); pre != nil {
		if pre.Changed {
			if err := s.saveDecision(ctx, pre.Next); err != nil {
				return *pre, err
			}
		}
		return *pre, nil
	}

	var prIsDraft *bool
	if s.fetcher != nil {
		if info, ferr := s.fetcher.FetchPRState(ctx, watch.PRSubject()); ferr == nil && info != nil {
			prIsDraft = info.Draft
			if ev.PRHeadSHA == "" && info.HeadSHA != "" {
				ev.PRHeadSHA = info.HeadSHA
			}
		}
	}

	dec := EvaluatePRWatchEvent(watch, ev, prIsDraft, settings, isSingleOwner, now)
	if dec.Changed {
		if err := s.saveDecision(ctx, dec.Next); err != nil {
			return dec, err
		}
	}
	return dec, nil
}

func (s *PRWatchStore) saveDecision(ctx context.Context, w PRWatchRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var expArg any
	if w.ExpiresAt != nil {
		expArg = w.ExpiresAt.UTC().Format(tsFormat)
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE bot_pr_watches
		SET status = ?, ci_rounds = ?, comment_count = ?, human_takeover = ?,
		    last_head_sha = ?, expires_at = ?, updated_at = ?
		WHERE id = ?`,
		w.Status, w.CIRounds, w.CommentCount, boolToInt(w.HumanTakeover),
		w.LastHeadSHA, expArg, w.UpdatedAt.UTC().Format(tsFormat), w.ID,
	)
	if err != nil {
		return err
	}
	s.runtime[w.ID] = prWatchRuntimeState{
		awaitingPush: w.AwaitingPush,
		draft:        w.Draft,
		pausedReason: w.PausedReason,
		humanAt:      w.HumanAt,
		lastEventAt:  w.LastEventAt,
	}
	return nil
}

func (s *PRWatchStore) getLocked(ctx context.Context, watchID string) (PRWatchRecord, error) {
	var w PRWatchRecord
	var itemUID, dispatchID, expRaw sql.NullString
	var createdRaw, updatedRaw string
	var takeoverInt int
	err := s.db.QueryRowContext(ctx, `
		SELECT id, bot_id, item_uid, repo_slug, pr_number, dispatch_id, status,
		       ci_rounds, comment_count, human_takeover, last_head_sha, expires_at,
		       created_at, updated_at
		FROM bot_pr_watches
		WHERE id = ?`, watchID).Scan(
		&w.ID, &w.BotID, &itemUID, &w.RepoSlug, &w.PRNumber, &dispatchID, &w.Status,
		&w.CIRounds, &w.CommentCount, &takeoverInt, &w.LastHeadSHA, &expRaw,
		&createdRaw, &updatedRaw,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return PRWatchRecord{}, ErrNotFound
	}
	if err != nil {
		return PRWatchRecord{}, err
	}
	w.ItemUID = itemUID.String
	w.DispatchID = dispatchID.String
	w.HumanTakeover = takeoverInt == 1
	w.CreatedAt, _ = time.Parse(time.RFC3339Nano, createdRaw)
	w.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updatedRaw)
	if expRaw.Valid && expRaw.String != "" {
		if t, perr := time.Parse(time.RFC3339Nano, expRaw.String); perr == nil {
			w.ExpiresAt = &t
			w.HumanAt = t.Add(-PRWatchInactivityCutoff)
		}
	}
	if rt, ok := s.runtime[w.ID]; ok {
		w.AwaitingPush = rt.awaitingPush
		w.Draft = rt.draft
		w.PausedReason = rt.pausedReason
		if !rt.humanAt.IsZero() {
			w.HumanAt = rt.humanAt
		}
		w.LastEventAt = rt.lastEventAt
	} else if w.Status == "paused" {
		if w.HumanTakeover {
			w.PausedReason = PRPauseHumanTakeover
		} else if w.CIRounds >= PRWatchMaxCICycles {
			w.PausedReason = PRPauseCIConflictCap
		} else if w.CommentCount >= PRWatchMaxCommentWakes {
			w.PausedReason = PRPauseCommentCap
		} else {
			w.PausedReason = PRPauseManualStop
		}
	}
	return w, nil
}

func isPRCommentEvent(k PRWatchEventKind) bool {
	return k == PREventReview || k == PREventReviewComment || k == PREventComment
}

func markWatchTerminal(w PRWatchRecord, term string, now time.Time) PRWatchRecord {
	next := w
	next.Status = "completed"
	if term == "merged" {
		next.PausedReason = PRPauseMerged
	} else {
		next.PausedReason = PRPauseClosed
	}
	next.AwaitingPush = false
	next.UpdatedAt = now.UTC()
	return next
}

func pauseWatchDecision(w PRWatchRecord, reason PRWatchPauseReason) PRWatchDecision {
	next := w
	next.Status = "paused"
	next.PausedReason = reason
	next.AwaitingPush = false
	detail := ""
	switch reason {
	case PRPauseCIConflictCap:
		detail = fmt.Sprintf("after %d automatic CI/conflict fix cycles without human input", PRWatchMaxCICycles)
	case PRPauseCommentCap:
		detail = fmt.Sprintf("after %d consecutive comment-only wakes with no new push or check changes", PRWatchMaxCommentWakes)
	case PRPauseHumanTakeover:
		detail = "because new commits were pushed directly to the branch outside this bot"
	}
	return PRWatchDecision{
		Kind:           "pause",
		Reason:         string(reason),
		HandOffMessage: fmt.Sprintf("Paused automatic PR watching on %s %s. Reply here to resume.", next.PRSubject(), detail),
		Next:           next,
		Changed:        true,
	}
}
