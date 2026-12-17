package items

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// UsageLimitAutoContinueGrace is the 10-minute grace window after a usage-limit reset.
	UsageLimitAutoContinueGrace = 10 * time.Minute
	// WaitingCheckBackDelay is the 3-day passive Waiting check-back threshold.
	WaitingCheckBackDelay = 72 * time.Hour
	// IdleSideChatCloseDelay is the 7-day quiet threshold for closing tabless side chats.
	IdleSideChatCloseDelay = 7 * 24 * time.Hour

	usageLimitWaitWhy = "usage_limit"
	checkBackWhy      = "check_back"
)

// UsageLimitStop describes one worker session paused on an agent usage limit.
type UsageLimitStop struct {
	SessionID    string
	Agent        string
	ResetAt      time.Time
	AutoContinue bool
}

// ActiveAt reports whether the usage-limit stop is still active at now (including
// the 10-minute auto-continue grace window).
func (u UsageLimitStop) ActiveAt(now time.Time) bool {
	if u.ResetAt.IsZero() {
		return false
	}
	deadline := u.ResetAt
	if u.AutoContinue {
		deadline = deadline.Add(UsageLimitAutoContinueGrace)
	}
	return now.Before(deadline)
}

// FormatUsageLimitWaitNote builds a concise Waiting note when every live worker
// session has an active usage-limit stop; returns empty string otherwise.
func FormatUsageLimitWaitNote(liveSessionIDs []string, stops map[string]UsageLimitStop, now time.Time) string {
	if len(liveSessionIDs) == 0 {
		return ""
	}
	var soonest *UsageLimitStop
	for _, sid := range liveSessionIDs {
		if sid == "" {
			return ""
		}
		stop, ok := stops[sid]
		if !ok || !stop.ActiveAt(now) {
			return ""
		}
		if soonest == nil || stop.ResetAt.Before(soonest.ResetAt) {
			cp := stop
			soonest = &cp
		}
	}
	if soonest == nil {
		return ""
	}
	agent := strings.TrimSpace(soonest.Agent)
	if agent == "" {
		agent = "Agent"
	}
	when := soonest.ResetAt.UTC().Format("Jan 2 15:04 UTC")
	if soonest.AutoContinue {
		return fmt.Sprintf("%s continues %s", agent, when)
	}
	return fmt.Sprintf("%s usage resets %s", agent, when)
}

// ReconcileUsageLimits moves in-progress items to waiting when all live linked
// workers are stopped on usage limits, and moves usage-limit-waiting items back
// to in-progress once any worker resumes or its reset+grace window expires.
func ReconcileUsageLimits(
	ctx context.Context,
	db *sql.DB,
	store *Store,
	stops map[string]UsageLimitStop,
	now time.Time,
) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT uid, status, version, wait_event_id
		FROM bot_items
		WHERE status IN ('in-progress', 'waiting')
		ORDER BY updated_at DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type candidate struct {
		uid         string
		status      ItemStatus
		version     int64
		waitEventID sql.NullInt64
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		var stRaw string
		if err := rows.Scan(&c.uid, &stRaw, &c.version, &c.waitEventID); err != nil {
			return nil, err
		}
		c.status = ItemStatus(stRaw)
		candidates = append(candidates, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var moved []string
	for _, c := range candidates {
		isUsageWait, curNote := inspectWaitEvent(ctx, db, c.waitEventID)
		if c.status == StatusWaiting && !isUsageWait {
			continue
		}
		liveSessions, err := liveWorkerSessionsForItem(ctx, db, c.uid)
		if err != nil {
			return moved, err
		}
		note := FormatUsageLimitWaitNote(liveSessions, stops, now)

		if c.status == StatusInProgress && note != "" {
			st := string(StatusWaiting)
			_, serr := store.Set(ctx, SetRequest{
				ItemUID:         c.uid,
				ExpectedVersion: c.version,
				Status:          &st,
				Note:            note,
				WaitWhy:         usageLimitWaitWhy,
				Actor:           Actor{Kind: "system", ID: "usage-limit"},
			})
			if serr == nil {
				moved = append(moved, c.uid)
			} else if !errors.Is(serr, ErrVersionConflict) {
				return moved, serr
			}
			continue
		}
		if c.status == StatusWaiting && isUsageWait {
			if note == "" {
				st := string(StatusInProgress)
				_, serr := store.Set(ctx, SetRequest{
					ItemUID:         c.uid,
					ExpectedVersion: c.version,
					Status:          &st,
					Actor:           Actor{Kind: "system", ID: "usage-limit"},
				})
				if serr == nil {
					moved = append(moved, c.uid)
				} else if !errors.Is(serr, ErrVersionConflict) {
					return moved, serr
				}
			} else if note != curNote {
				st := string(StatusWaiting)
				_, serr := store.Set(ctx, SetRequest{
					ItemUID:         c.uid,
					ExpectedVersion: c.version,
					Status:          &st,
					Note:            note,
					WaitWhy:         usageLimitWaitWhy,
					Actor:           Actor{Kind: "system", ID: "usage-limit"},
				})
				if serr == nil {
					moved = append(moved, c.uid)
				} else if !errors.Is(serr, ErrVersionConflict) {
					return moved, serr
				}
			}
		}
	}
	return moved, nil
}

// RunWaitingCheckBacks posts one idempotent check-back comment (and owed mail)
// per passive Waiting episode past 3 days with no active automation or live worker.
func RunWaitingCheckBacks(ctx context.Context, db *sql.DB, store *Store, now time.Time) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT i.uid, i.number, i.wait_event_id, COALESCE(e.created_at, i.updated_at)
		FROM bot_items i
		JOIN bots b ON b.id = i.bot_id
		LEFT JOIN bot_item_events e ON e.id = i.wait_event_id
		WHERE i.status = 'waiting'
		  AND b.paused = 0
		ORDER BY i.updated_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type row struct {
		uid         string
		number      int
		waitEventID sql.NullInt64
		waitAtRaw   string
	}
	var candidates []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.uid, &r.number, &r.waitEventID, &r.waitAtRaw); err != nil {
			return nil, err
		}
		candidates = append(candidates, r)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	cutoff := now.UTC().Add(-WaitingCheckBackDelay)
	var checked []string
	for _, c := range candidates {
		waitAt, err := time.Parse(time.RFC3339Nano, c.waitAtRaw)
		if err != nil || waitAt.After(cutoff) {
			continue
		}
		if hasActiveWaitAutomationOrWorker(ctx, db, c.uid) {
			continue
		}
		minID := int64(0)
		if c.waitEventID.Valid {
			minID = c.waitEventID.Int64
		}
		if alreadyCheckedBack(ctx, db, c.uid, minID) {
			continue
		}
		text := fmt.Sprintf(
			"Item #%d has been waiting for over 3 days with no active automation; check whether it is ready to resume or close.",
			c.number,
		)
		_, err = store.Comment(ctx, CommentRequest{
			ItemUID:   c.uid,
			Text:      text,
			Why:       checkBackWhy,
			Actor:     Actor{Kind: "system", ID: "waiting-check-back"},
			QueueMail: true,
		})
		if err != nil {
			return checked, err
		}
		checked = append(checked, c.uid)
	}
	return checked, nil
}

// SideChatCandidate summarizes eligibility inputs for tabless side-chat auto-close.
type SideChatCandidate struct {
	BotID                string
	SessionID            string
	Kind                 string
	IsHome               bool
	HasOpenTab           bool
	SubscriberCount      int
	HasActiveRun         bool
	HasEnabledAutomation bool
	HasQueuedSubmission  bool
	LinkedItemClosed     bool
	LastActivityAt       time.Time
}

// SideChatCloseDecision records a side chat eligible for automatic closing.
type SideChatCloseDecision struct {
	BotID     string
	SessionID string
	Reason    string
}

// EvaluateSideChatClose determines whether a tabless side chat may auto-close
// because its linked item closed ("task") or it stayed idle >= 7 days ("quiet").
func EvaluateSideChatClose(c SideChatCandidate, now time.Time) (bool, string) {
	if c.IsHome || c.Kind == "home" || c.Kind == "group" || c.Kind == "worker" {
		return false, ""
	}
	if c.HasOpenTab || c.SubscriberCount > 0 || c.HasActiveRun || c.HasEnabledAutomation || c.HasQueuedSubmission {
		return false, ""
	}
	if c.LinkedItemClosed {
		return true, "task"
	}
	if !c.LastActivityAt.IsZero() && !now.UTC().Before(c.LastActivityAt.UTC().Add(IdleSideChatCloseDelay)) {
		return true, "quiet"
	}
	return false, ""
}

// FindCloseableSideChats inspects bot_sessions for botID and returns tabless
// side chats eligible for automatic close.
func FindCloseableSideChats(
	ctx context.Context,
	db *sql.DB,
	botID string,
	openTabs map[string]bool,
	activeSubscribers map[string]int,
	now time.Time,
) ([]SideChatCloseDecision, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT bot_id, chat_session_id, is_home, kind, COALESCE(NULLIF(last_activity_at, ''), created_at)
		FROM bot_sessions
		WHERE bot_id = ? AND is_home = 0 AND kind = 'chat'
		ORDER BY created_at ASC`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type sessionRow struct {
		botID     string
		sessionID string
		isHome    bool
		kind      string
		lastAct   time.Time
	}
	var sessions []sessionRow
	for rows.Next() {
		var bID, sessID, kind, actRaw string
		var isHomeInt int
		if err := rows.Scan(&bID, &sessID, &isHomeInt, &kind, &actRaw); err != nil {
			_ = rows.Close()
			return nil, err
		}
		lastAct, _ := time.Parse(time.RFC3339Nano, actRaw)
		sessions = append(sessions, sessionRow{
			botID:     bID,
			sessionID: sessID,
			isHome:    isHomeInt == 1,
			kind:      kind,
			lastAct:   lastAct,
		})
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	var decisions []SideChatCloseDecision
	for _, sr := range sessions {
		cand := SideChatCandidate{
			BotID:                sr.botID,
			SessionID:            sr.sessionID,
			Kind:                 sr.kind,
			IsHome:               sr.isHome,
			HasOpenTab:           openTabs[sr.sessionID],
			SubscriberCount:      activeSubscribers[sr.sessionID],
			HasActiveRun:         sessionHasActiveRun(ctx, db, sr.sessionID),
			HasEnabledAutomation: botHasEnabledSchedule(ctx, db, sr.botID, sr.sessionID),
			HasQueuedSubmission:  sessionHasQueuedCards(ctx, db, sr.sessionID),
			LinkedItemClosed:     sessionLinkedItemClosed(ctx, db, sr.botID, sr.sessionID),
			LastActivityAt:       sr.lastAct,
		}
		if ok, reason := EvaluateSideChatClose(cand, now); ok {
			decisions = append(decisions, SideChatCloseDecision{
				BotID:     sr.botID,
				SessionID: sr.sessionID,
				Reason:    reason,
			})
		}
	}
	return decisions, nil
}

func inspectWaitEvent(ctx context.Context, db *sql.DB, waitEventID sql.NullInt64) (bool, string) {
	if !waitEventID.Valid {
		return false, ""
	}
	var dataRaw string
	if err := db.QueryRowContext(ctx, `SELECT data_json FROM bot_item_events WHERE id = ?`, waitEventID.Int64).Scan(&dataRaw); err != nil {
		return false, ""
	}
	var data map[string]any
	if err := json.Unmarshal([]byte(dataRaw), &data); err != nil {
		return false, ""
	}
	why, _ := data["why"].(string)
	note, _ := data["note"].(string)
	return why == usageLimitWaitWhy, note
}

func liveWorkerSessionsForItem(ctx context.Context, db *sql.DB, itemUID string) ([]string, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT COALESCE(d.chat_session_id, '')
		FROM bot_worker_dispatches d
		WHERE (
			d.item_uid = ?
			OR d.dispatch_id IN (
				SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = 'worker'
			)
		)
		AND d.state IN ('starting', 'ready', 'start_unknown')`, itemUID, itemUID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sessions []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			return nil, err
		}
		sessions = append(sessions, sid)
	}
	return sessions, rows.Err()
}

func hasActiveWaitAutomationOrWorker(ctx context.Context, db *sql.DB, itemUID string) bool {
	var count int
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM bot_schedules
		WHERE enabled = 1 AND (
			item_uid = ?
			OR id IN (SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = 'schedule')
		)`, itemUID, itemUID).Scan(&count); err == nil && count > 0 {
		return true
	}
	if err := db.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM bot_worker_dispatches
		WHERE state IN ('starting', 'ready', 'start_unknown', 'stopping', 'stop_unknown') AND (
			item_uid = ?
			OR dispatch_id IN (SELECT ref FROM bot_item_links WHERE item_uid = ? AND kind = 'worker')
		)`, itemUID, itemUID).Scan(&count); err == nil && count > 0 {
		return true
	}
	return false
}

func alreadyCheckedBack(ctx context.Context, db *sql.DB, itemUID string, afterEventID int64) bool {
	rows, err := db.QueryContext(ctx, `
		SELECT data_json FROM bot_item_events
		WHERE item_uid = ? AND kind = 'comment' AND id > ?`, itemUID, afterEventID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var data map[string]any
		if json.Unmarshal([]byte(raw), &data) == nil {
			if why, _ := data["why"].(string); why == checkBackWhy {
				return true
			}
		}
	}
	return false
}

func sessionHasActiveRun(ctx context.Context, db *sql.DB, sessionID string) bool {
	var count int
	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM bot_orchestration_runs
		WHERE coordinator_session_id = ? AND status = 'active'`, sessionID).Scan(&count)
	return count > 0
}

func botHasEnabledSchedule(ctx context.Context, db *sql.DB, botID, sessionID string) bool {
	rows, err := db.QueryContext(ctx, `
		SELECT e.actor_json
		FROM bot_schedules s
		JOIN bot_item_events e ON e.item_uid = s.item_uid
		WHERE s.bot_id = ? AND s.enabled = 1 AND e.kind = 'created'`, botID)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if rows.Scan(&raw) != nil {
			continue
		}
		var a Actor
		if json.Unmarshal([]byte(raw), &a) == nil && a.SessionID == sessionID {
			return true
		}
	}
	return false
}

func sessionHasQueuedCards(ctx context.Context, db *sql.DB, sessionID string) bool {
	var count int
	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_queue_cards WHERE session_id = ?`, sessionID).Scan(&count)
	return count > 0
}

func sessionLinkedItemClosed(ctx context.Context, db *sql.DB, botID, sessionID string) bool {
	rows, err := db.QueryContext(ctx, `
		SELECT i.status, e.actor_json
		FROM bot_items i
		JOIN bot_item_events e ON e.item_uid = i.uid
		WHERE i.bot_id = ? AND e.kind = 'created'`, botID)
	if err != nil {
		return false
	}
	defer rows.Close()
	openCount := 0
	closedCount := 0
	for rows.Next() {
		var statusRaw, actorRaw string
		if rows.Scan(&statusRaw, &actorRaw) != nil {
			continue
		}
		var a Actor
		if json.Unmarshal([]byte(actorRaw), &a) != nil || a.SessionID != sessionID {
			continue
		}
		if ItemStatus(statusRaw).IsOpen() {
			openCount++
		} else {
			closedCount++
		}
	}
	return openCount == 0 && closedCount > 0
}
