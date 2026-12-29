package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
	"weak"

	"github.com/Rycen7822/NeoWarp/core/bots"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultChatListLimit       = 50
	maxChatListLimit           = 200
	defaultChatReadLimit       = 30
	maxChatReadLimit           = 200
	defaultMaxItemChars        = 1200
	maxAllowedItemChars        = 16000
	defaultItemOutputMaxBytes  = 32768
	maxItemOutputMaxBytes      = 262144
	activeSessionWindowSeconds = 1800
	maxBotRelayHops            = 4
	botRelayHopTTL             = 10 * time.Minute
	botRelayPairWindow         = 60 * time.Second
	maxBotRelayPairMessages    = 6
)

type botHopRecord struct {
	hop        int
	recordedAt time.Time
}

type botRelayGuard struct {
	mu             sync.Mutex
	incomingHop    map[string]botHopRecord
	pairTimestamps map[string][]time.Time
}

var (
	daemonRelayGuardsMu sync.Mutex
	daemonRelayGuards   = map[weak.Pointer[Daemon]]*botRelayGuard{}
)

func (d *Daemon) relayGuard() *botRelayGuard {
	wp := weak.Make(d)
	daemonRelayGuardsMu.Lock()
	if g := daemonRelayGuards[wp]; g != nil {
		daemonRelayGuardsMu.Unlock()
		return g
	}
	g := &botRelayGuard{
		incomingHop:    make(map[string]botHopRecord),
		pairTimestamps: make(map[string][]time.Time),
	}
	daemonRelayGuards[wp] = g
	daemonRelayGuardsMu.Unlock()
	runtime.AddCleanup(d, func(key weak.Pointer[Daemon]) {
		daemonRelayGuardsMu.Lock()
		delete(daemonRelayGuards, key)
		daemonRelayGuardsMu.Unlock()
	}, wp)
	return g
}

func relayPairKey(a, b string) string {
	if a <= b {
		return a + "|" + b
	}
	return b + "|" + a
}

func (g *botRelayGuard) reserve(fromKey, toSessionID string, now time.Time) (int, func(), error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	g.mu.Lock()
	defer g.mu.Unlock()

	callerHop := 0
	if rec, ok := g.incomingHop[fromKey]; ok {
		if now.Sub(rec.recordedAt) <= botRelayHopTTL {
			callerHop = rec.hop
		} else {
			delete(g.incomingHop, fromKey)
		}
	}
	nextHop := callerHop + 1
	if nextHop > maxBotRelayHops {
		return 0, nil, rpcErr(
			rpcv1.CodeResourceExhausted,
			fmt.Sprintf(
				"cross-session relay hop limit exceeded (%d/%d); stop auto-relaying and report to the owner",
				nextHop, maxBotRelayHops,
			),
		)
	}

	pairKey := relayPairKey(fromKey, toSessionID)
	cutoff := now.Add(-botRelayPairWindow)
	existing := g.pairTimestamps[pairKey]
	kept := existing[:0]
	for _, ts := range existing {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	if len(kept) >= maxBotRelayPairMessages {
		g.pairTimestamps[pairKey] = kept
		return 0, nil, rpcErr(
			rpcv1.CodeResourceExhausted,
			fmt.Sprintf(
				"cross-session message rate limit exceeded (%d messages per %s for pair %s)",
				maxBotRelayPairMessages, botRelayPairWindow, pairKey,
			),
		)
	}
	kept = append(kept, now)
	g.pairTimestamps[pairKey] = kept
	stamp := now
	rollback := func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		list := g.pairTimestamps[pairKey]
		for i := len(list) - 1; i >= 0; i-- {
			if list[i].Equal(stamp) {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(g.pairTimestamps, pairKey)
		} else {
			g.pairTimestamps[pairKey] = list
		}
	}
	return nextHop, rollback, nil
}

func (g *botRelayGuard) commitIncomingHop(toSessionID string, hop int, now time.Time) {
	if strings.TrimSpace(toSessionID) == "" {
		return
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	g.mu.Lock()
	g.incomingHop[toSessionID] = botHopRecord{hop: hop, recordedAt: now}
	g.mu.Unlock()
}

func formatActivityAge(now, ts time.Time) (string, *int64, string) {
	if ts.IsZero() {
		return "", nil, ""
	}
	tsUTC := ts.UTC()
	iso := chatjournal.FormatTime(tsUTC)
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sec := int64(now.UTC().Sub(tsUTC).Seconds())
	if sec < 0 {
		sec = 0
	}
	idle := sec
	return iso, &idle, formatCompactDuration(sec)
}

func formatCompactDuration(totalSec int64) string {
	if totalSec < 0 {
		totalSec = 0
	}
	if totalSec < 60 {
		return fmt.Sprintf("%ds", totalSec)
	}
	if totalSec < 3600 {
		m := totalSec / 60
		s := totalSec % 60
		if s == 0 {
			return fmt.Sprintf("%dm", m)
		}
		return fmt.Sprintf("%dm%ds", m, s)
	}
	if totalSec < 86400 {
		h := totalSec / 3600
		m := (totalSec % 3600) / 60
		if m == 0 {
			return fmt.Sprintf("%dh", h)
		}
		return fmt.Sprintf("%dh%dm", h, m)
	}
	d := totalSec / 86400
	h := (totalSec % 86400) / 3600
	if h == 0 {
		return fmt.Sprintf("%dd", d)
	}
	return fmt.Sprintf("%dd%dh", d, h)
}

func (d *Daemon) currentChatService() *chat.Service {
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	return svc
}

func (d *Daemon) handleBotCollab(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	args map[string]any,
) (any, error) {
	action := strings.ToLower(strings.TrimSpace(firstArgString(args, "action")))
	if action == "" {
		return nil, invalidParamsErr(errors.New("bot.collab requires action"))
	}
	params := map[string]any{}
	if rawParams, exists := args["params"]; exists && rawParams != nil {
		m, ok := rawParams.(map[string]any)
		if !ok {
			return nil, invalidParamsErr(errors.New("bot.collab params must be an object"))
		}
		params = m
	}
	switch action {
	case "bots":
		return d.handleBotCollabBots(ctx, params)
	case "bot_sessions":
		return d.handleBotCollabBotSessions(ctx, params)
	case "sessions":
		return d.handleBotCollabSessions(ctx, caller, params)
	case "read":
		return d.handleBotCollabRead(ctx, caller, params)
	case "item_output":
		return d.handleBotCollabItemOutput(ctx, params)
	case "send":
		return d.handleBotCollabSend(ctx, caller, params)
	default:
		return nil, invalidParamsErr(fmt.Errorf("unsupported bot.collab action %q", action))
	}
}

type botActivityStats struct {
	needs               map[string]int
	running             map[string]int
	queued              map[string]int
	activeSessionCount  map[string]int
	lastActivityTS      map[string]time.Time
	defaultSessionID    map[string]string
	homeSessionID       map[string]string
	closedDefault       map[string]bool
	latestOpenSessionID map[string]string
	latestOpenSessionTS map[string]time.Time
	sessionRunning      map[string]bool
	sessionActiveTurn   map[string]string
	sessionQueued       map[string]int
	sessionLastActivity map[string]time.Time
}

func (d *Daemon) collectBotActivityStats(ctx context.Context) *botActivityStats {
	stats := &botActivityStats{
		needs:               make(map[string]int),
		running:             make(map[string]int),
		queued:              make(map[string]int),
		activeSessionCount:  make(map[string]int),
		lastActivityTS:      make(map[string]time.Time),
		defaultSessionID:    make(map[string]string),
		homeSessionID:       make(map[string]string),
		closedDefault:       make(map[string]bool),
		latestOpenSessionID: make(map[string]string),
		latestOpenSessionTS: make(map[string]time.Time),
		sessionRunning:      make(map[string]bool),
		sessionActiveTurn:   make(map[string]string),
		sessionQueued:       make(map[string]int),
		sessionLastActivity: make(map[string]time.Time),
	}
	if pol := d.policyEngine(); pol != nil {
		for _, appr := range pol.PendingApprovals() {
			if appr.BotID != "" {
				stats.needs[appr.BotID]++
			}
		}
	}
	db, err := d.readOnlyDB(ctx)
	if err != nil || db == nil {
		return stats
	}
	if rows, err := db.QueryContext(ctx, `SELECT bot_id, COUNT(*) FROM bot_items WHERE status = 'needs-you' GROUP BY bot_id`); err == nil {
		for rows.Next() {
			var id string
			var cnt int
			if rows.Scan(&id, &cnt) == nil {
				stats.needs[id] += cnt
			}
		}
		_ = rows.Close()
	}
	if rows, err := db.QueryContext(ctx, `SELECT bot_id, COUNT(*) FROM bot_skill_proposals WHERE status = 'pending' GROUP BY bot_id`); err == nil {
		for rows.Next() {
			var id string
			var cnt int
			if rows.Scan(&id, &cnt) == nil {
				stats.needs[id] += cnt
			}
		}
		_ = rows.Close()
	}

	chatSvc := d.currentChatService()
	rows, err := db.QueryContext(ctx, `
		SELECT bs.bot_id,
		       bs.chat_session_id,
		       bs.is_home,
		       COALESCE(cs.closed_at, ''),
		       COALESCE(cs.claim_status, ''),
		       COALESCE(st.active_turn_item_id, ''),
		       COALESCE(NULLIF(st.last_activity_at, ''), NULLIF(bs.last_activity_at, ''), cs.updated_at, cs.created_at),
		       (SELECT COUNT(*) FROM chat_queue_cards qc
		        WHERE qc.session_id = cs.id
		          AND qc.epoch = COALESCE(NULLIF(st.epoch, ''), 'epoch-1')
		          AND qc.state IN ('waiting', 'editing'))
		FROM bot_sessions bs
		JOIN chat_sessions cs ON cs.id = bs.chat_session_id
		LEFT JOIN chat_state st ON st.session_id = cs.id`)
	if err == nil {
		for rows.Next() {
			var (
				botID, sessID, closedAt, claimStatus, activeTurn, lastActRaw string
				isHomeInt, queuedCnt                                         int
			)
			if rows.Scan(&botID, &sessID, &isHomeInt, &closedAt, &claimStatus, &activeTurn, &lastActRaw, &queuedCnt) != nil {
				continue
			}
			isClosed := strings.TrimSpace(closedAt) != "" || strings.EqualFold(strings.TrimSpace(claimStatus), "closed")
			lastTS := chatjournal.ParseTime(strings.TrimSpace(lastActRaw))
			if !lastTS.IsZero() {
				stats.sessionLastActivity[sessID] = lastTS
				if prev, ok := stats.lastActivityTS[botID]; !ok || lastTS.After(prev) {
					stats.lastActivityTS[botID] = lastTS
				}
			}
			if sessID == formatBotSessionIDForControl(botID, "default") && isClosed {
				stats.closedDefault[botID] = true
			}
			if isClosed {
				continue
			}
			stats.activeSessionCount[botID]++
			activeTurn = strings.TrimSpace(activeTurn)
			liveRunning := chatSvc != nil && chatSvc.IsSessionLiveRunning(sessID)
			isRunning := activeTurn != "" || liveRunning
			stats.sessionRunning[sessID] = isRunning
			stats.sessionActiveTurn[sessID] = activeTurn
			stats.sessionQueued[sessID] = queuedCnt
			stats.queued[botID] += queuedCnt
			if isRunning {
				stats.running[botID]++
			}
			if isHomeInt == 1 && stats.homeSessionID[botID] == "" {
				stats.homeSessionID[botID] = sessID
			}
			if prevTS, ok := stats.latestOpenSessionTS[botID]; !ok || lastTS.After(prevTS) {
				stats.latestOpenSessionTS[botID] = lastTS
				stats.latestOpenSessionID[botID] = sessID
			}
		}
		_ = rows.Close()
	}
	return stats
}

func applyBotActivityStats(rec *rpcv1.BotRecord, b bots.Bot, stats *botActivityStats, now time.Time) {
	if stats == nil {
		return
	}
	rec.NeedsYouCount = stats.needs[b.ID]
	rec.RunningCount = stats.running[b.ID]
	rec.ActiveSessionCount = stats.activeSessionCount[b.ID]

	defSess := stats.homeSessionID[b.ID]
	if defSess == "" && !stats.closedDefault[b.ID] {
		defSess = formatBotSessionIDForControl(b.ID, "default")
	}
	if defSess == "" {
		defSess = stats.latestOpenSessionID[b.ID]
	}
	rec.DefaultSessionID = defSess

	lastTS := stats.lastActivityTS[b.ID]
	if lastTS.IsZero() {
		lastTS = b.UpdatedAt
	}
	if lastTS.IsZero() {
		lastTS = b.CreatedAt
	}
	iso, idle, ago := formatActivityAge(now, lastTS)
	rec.LastActivityAt = iso
	rec.IdleSeconds = idle
	rec.LastActivityAgo = ago
}

type botCollabBotEntry struct {
	rpcv1.BotRecord
	Sessions []rpcv1.BotSessionRecord `json:"sessions,omitempty"`
}

func (d *Daemon) handleBotCollabBots(ctx context.Context, params map[string]any) (any, error) {
	now := time.Now().UTC()
	activeOnly := argBool(params, "active_only")
	runningOnly := argBool(params, "running_only")
	includePaused := true
	if v, ok := params["include_paused"].(bool); ok {
		includePaused = v
	}
	includeSessions := argBool(params, "include_sessions")

	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.ListBots(ctx)
	if err != nil {
		return nil, mapBotsError(err)
	}
	stats := d.collectBotActivityStats(ctx)

	var sessionsByBot map[string][]rpcv1.BotSessionRecord
	if includeSessions {
		allSessions, serr := d.listEnrichedBotSessions(ctx, now, "", false, 0, true)
		if serr != nil {
			return nil, serr
		}
		sessionsByBot = make(map[string][]rpcv1.BotSessionRecord)
		for _, s := range allSessions {
			sessionsByBot[s.BotID] = append(sessionsByBot[s.BotID], s)
		}
	}

	entries := make([]botCollabBotEntry, 0, len(list))
	for _, b := range list {
		if !includePaused && b.Paused {
			continue
		}
		rec := botRecordFromBot(svc, b, 0, 0)
		applyBotActivityStats(&rec, b, stats, now)
		if runningOnly && rec.RunningCount == 0 {
			continue
		}
		if activeOnly {
			recent := rec.IdleSeconds != nil && *rec.IdleSeconds <= activeSessionWindowSeconds
			if b.Paused || (rec.RunningCount == 0 && stats.queued[b.ID] == 0 && !recent) {
				continue
			}
		}
		entry := botCollabBotEntry{BotRecord: rec}
		if includeSessions {
			entry.Sessions = sessionsByBot[b.ID]
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].RunningCount != entries[j].RunningCount {
			return entries[i].RunningCount > entries[j].RunningCount
		}
		if entries[i].LastActivityAt != entries[j].LastActivityAt {
			return entries[i].LastActivityAt > entries[j].LastActivityAt
		}
		return entries[i].ID < entries[j].ID
	})
	return map[string]any{
		"server_now": chatjournal.FormatTime(now),
		"suspended":  d.botsSuspended.Load(),
		"total":      len(entries),
		"bots":       entries,
	}, nil
}

func (d *Daemon) handleBotCollabBotSessions(ctx context.Context, params map[string]any) (any, error) {
	now := time.Now().UTC()
	botRef := firstArgString(params, "bot_id")
	runningOnly := argBool(params, "running_only")
	updatedWithin := argInt64(params, "updated_within_seconds")

	sessions, err := d.listEnrichedBotSessions(ctx, now, botRef, runningOnly, updatedWithin, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"server_now": chatjournal.FormatTime(now),
		"total":      len(sessions),
		"sessions":   sessions,
	}, nil
}

func (d *Daemon) listEnrichedBotSessions(
	ctx context.Context,
	now time.Time,
	botRef string,
	runningOnly bool,
	updatedWithinSeconds int64,
	sortByActivity bool,
) ([]rpcv1.BotSessionRecord, error) {
	svc, err := d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	resolvedBotID := strings.TrimSpace(botRef)
	if resolvedBotID != "" {
		b, berr := d.lookupBotByIDOrSlug(ctx, svc, resolvedBotID)
		if berr != nil {
			return nil, mapBotsError(berr)
		}
		resolvedBotID = b.ID
	}
	rawList, err := svc.ListSessions(ctx, rpcv1.BotSessionListParams{BotID: resolvedBotID})
	if err != nil {
		return nil, mapBotsError(err)
	}
	stats := d.collectBotActivityStats(ctx)
	out := make([]rpcv1.BotSessionRecord, 0, len(rawList))
	for _, rec := range rawList {
		rec.IsRunning = stats.sessionRunning[rec.SessionID]
		rec.ActiveTurnItemID = stats.sessionActiveTurn[rec.SessionID]
		rec.QueuedCount = stats.sessionQueued[rec.SessionID]

		ts := stats.sessionLastActivity[rec.SessionID]
		if ts.IsZero() {
			ts = chatjournal.ParseTime(strings.TrimSpace(rec.LastActivityAt))
		}
		if ts.IsZero() {
			ts = chatjournal.ParseTime(strings.TrimSpace(rec.CreatedAt))
		}
		if !ts.IsZero() {
			iso, idle, ago := formatActivityAge(now, ts)
			rec.LastActivityAt = iso
			rec.IdleSeconds = idle
			rec.LastActivityAgo = ago
		}
		if runningOnly && !rec.IsRunning {
			continue
		}
		if updatedWithinSeconds > 0 {
			if rec.IdleSeconds == nil || *rec.IdleSeconds > updatedWithinSeconds {
				continue
			}
		}
		out = append(out, rec)
	}
	if sortByActivity {
		sort.Slice(out, func(i, j int) bool {
			if out[i].IsRunning != out[j].IsRunning {
				return out[i].IsRunning
			}
			if out[i].LastActivityAt != out[j].LastActivityAt {
				return out[i].LastActivityAt > out[j].LastActivityAt
			}
			if out[i].IsHome != out[j].IsHome {
				return out[i].IsHome
			}
			return out[i].SessionID < out[j].SessionID
		})
	}
	return out, nil
}

type enrichedSessionSummary struct {
	ID                   string `json:"id"`
	Title                string `json:"title,omitempty"`
	SessionKind          string `json:"session_kind"`
	ProviderKind         string `json:"provider_kind,omitempty"`
	ClaimStatus          string `json:"claim_status,omitempty"`
	IsSelf               bool   `json:"is_self,omitempty"`
	IsRunning            bool   `json:"is_running"`
	ActiveTurnItemID     string `json:"active_turn_item_id,omitempty"`
	QueuedCount          int    `json:"queued_count"`
	PendingApprovalCount int    `json:"pending_approval_count"`
	LastSequence         int64  `json:"last_sequence"`
	LastActivityAt       string `json:"last_activity_at,omitempty"`
	IdleSeconds          *int64 `json:"idle_seconds,omitempty"`
	LastActivityAgo      string `json:"last_activity_ago,omitempty"`
	CreatedAt            string `json:"created_at,omitempty"`
	ClosedAt             string `json:"closed_at,omitempty"`
	ProjectID            string `json:"project_id,omitempty"`
	ProjectName          string `json:"project_name,omitempty"`
	WorkspaceID          string `json:"workspace_id,omitempty"`
	WorkspaceName        string `json:"workspace_name,omitempty"`
	WorkspaceDir         string `json:"workspace_dir,omitempty"`
	BotID                string `json:"bot_id,omitempty"`
	BotSlug              string `json:"bot_slug,omitempty"`
	BotName              string `json:"bot_name,omitempty"`
	BotPaused            bool   `json:"bot_paused,omitempty"`
	IsHome               bool   `json:"is_home,omitempty"`
	lastActivityTS       time.Time
}

type enrichedSessionFilter struct {
	SessionID            string
	CallerSessionID      string
	Kind                 string
	BotID                string
	ProjectID            string
	WorkspaceID          string
	ActiveOnly           bool
	RunningOnly          bool
	UpdatedWithinSeconds int64
	IncludeClosed        bool
	Limit                int
}

func (d *Daemon) handleBotCollabSessions(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	params map[string]any,
) (any, error) {
	now := time.Now().UTC()
	kind := strings.ToLower(strings.TrimSpace(firstArgString(params, "kind")))
	switch kind {
	case "", "all", "project", "bot", "worker", "group":
	default:
		return nil, invalidParamsErr(fmt.Errorf("invalid kind %q (expected all|project|bot|worker|group)", kind))
	}
	limit := argInt(params, "limit")
	if limit <= 0 {
		limit = defaultChatListLimit
	}
	if limit > maxChatListLimit {
		limit = maxChatListLimit
	}
	sessions, total, err := d.queryEnrichedSessions(ctx, now, enrichedSessionFilter{
		CallerSessionID:      strings.TrimSpace(caller.SessionID),
		Kind:                 kind,
		BotID:                firstArgString(params, "bot_id"),
		ProjectID:            firstArgString(params, "project_id"),
		WorkspaceID:          firstArgString(params, "workspace_id"),
		ActiveOnly:           argBool(params, "active_only"),
		RunningOnly:          argBool(params, "running_only"),
		UpdatedWithinSeconds: argInt64(params, "updated_within_seconds"),
		IncludeClosed:        argBool(params, "include_closed"),
		Limit:                limit,
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"server_now": chatjournal.FormatTime(now),
		"total":      total,
		"sessions":   sessions,
	}, nil
}

func (d *Daemon) queryEnrichedSessions(
	ctx context.Context,
	now time.Time,
	filter enrichedSessionFilter,
) ([]enrichedSessionSummary, int, error) {
	db, err := d.readOnlyDB(ctx)
	if err != nil {
		return nil, 0, err
	}
	if db == nil {
		return []enrichedSessionSummary{}, 0, nil
	}

	pendingBySession := make(map[string]int)
	chatSvc := d.currentChatService()
	if chatSvc != nil {
		if prompts, perr := chatSvc.ListPrompts(ctx, filter.SessionID); perr == nil {
			for _, pr := range prompts {
				if sid := strings.TrimSpace(pr.SessionID); sid != "" {
					pendingBySession[sid]++
				}
			}
		}
	}
	if pol := d.policyEngine(); pol != nil {
		for _, appr := range pol.PendingApprovals() {
			if sid, ok := strings.CutPrefix(strings.TrimSpace(appr.RunID), "session:"); ok && sid != "" {
				pendingBySession[sid]++
			}
		}
	}

	query := `
		SELECT cs.id,
		       COALESCE(cs.title, ''),
		       COALESCE(cs.provider_kind, ''),
		       COALESCE(cs.claim_status, ''),
		       COALESCE(cs.workspace_id, ''),
		       COALESCE(cs.workspace_dir, ''),
		       COALESCE(cs.created_at, ''),
		       COALESCE(cs.closed_at, ''),
		       COALESCE(st.last_sequence, 0),
		       COALESCE(st.active_turn_item_id, ''),
		       COALESCE(NULLIF(st.last_activity_at, ''), NULLIF(bs.last_activity_at, ''), cs.updated_at, cs.created_at),
		       COALESCE(bs.bot_id, ''),
		       COALESCE(bs.is_home, 0),
		       COALESCE(bs.kind, ''),
		       COALESCE(b.slug, ''),
		       COALESCE(b.name, ''),
		       COALESCE(b.paused, 0),
		       COALESCE(w.project_id, ''),
		       COALESCE(w.display_name, ''),
		       COALESCE(p.display_name, ''),
		       (SELECT COUNT(*) FROM chat_queue_cards qc
		        WHERE qc.session_id = cs.id
		          AND qc.epoch = COALESCE(NULLIF(st.epoch, ''), 'epoch-1')
		          AND qc.state IN ('waiting', 'editing')),
		       EXISTS(SELECT 1 FROM bot_worker_dispatches wd WHERE wd.chat_session_id = cs.id)
		FROM chat_sessions cs
		LEFT JOIN chat_state st ON st.session_id = cs.id
		LEFT JOIN bot_sessions bs ON bs.chat_session_id = cs.id
		LEFT JOIN bots b ON b.id = bs.bot_id
		LEFT JOIN workspaces w ON w.id = cs.workspace_id
		LEFT JOIN projects p ON p.id = w.project_id`
	var args []any
	var conds []string
	if sid := strings.TrimSpace(filter.SessionID); sid != "" {
		conds = append(conds, "cs.id = ?")
		args = append(args, sid)
	} else if !filter.IncludeClosed {
		conds = append(conds, "cs.closed_at IS NULL AND cs.claim_status <> 'closed'")
	}
	if len(conds) > 0 {
		query += " WHERE " + strings.Join(conds, " AND ")
	}

	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()

	wantKind := strings.ToLower(strings.TrimSpace(filter.Kind))
	wantBot := strings.TrimSpace(filter.BotID)
	wantProj := strings.TrimSpace(filter.ProjectID)
	wantWS := strings.TrimSpace(filter.WorkspaceID)

	matched := make([]enrichedSessionSummary, 0)
	for rows.Next() {
		var (
			rec                                   enrichedSessionSummary
			lastActRaw, bsKind                    string
			isHomeInt, botPausedInt, hasWorkerInt int
		)
		if scanErr := rows.Scan(
			&rec.ID,
			&rec.Title,
			&rec.ProviderKind,
			&rec.ClaimStatus,
			&rec.WorkspaceID,
			&rec.WorkspaceDir,
			&rec.CreatedAt,
			&rec.ClosedAt,
			&rec.LastSequence,
			&rec.ActiveTurnItemID,
			&lastActRaw,
			&rec.BotID,
			&isHomeInt,
			&bsKind,
			&rec.BotSlug,
			&rec.BotName,
			&botPausedInt,
			&rec.ProjectID,
			&rec.WorkspaceName,
			&rec.ProjectName,
			&rec.QueuedCount,
			&hasWorkerInt,
		); scanErr != nil {
			return nil, 0, scanErr
		}
		rec.ActiveTurnItemID = strings.TrimSpace(rec.ActiveTurnItemID)
		rec.IsHome = isHomeInt != 0
		rec.BotPaused = botPausedInt != 0
		rec.IsSelf = filter.CallerSessionID != "" && rec.ID == filter.CallerSessionID
		liveRunning := chatSvc != nil && chatSvc.IsSessionLiveRunning(rec.ID)
		rec.IsRunning = rec.ActiveTurnItemID != "" || liveRunning
		rec.PendingApprovalCount = pendingBySession[rec.ID]

		switch {
		case strings.EqualFold(bsKind, "worker") || hasWorkerInt != 0:
			rec.SessionKind = "worker"
		case strings.EqualFold(bsKind, "group"):
			rec.SessionKind = "group"
		case rec.BotID != "" || strings.HasPrefix(rec.ID, "bot-"):
			rec.SessionKind = "bot"
		default:
			rec.SessionKind = "project"
		}

		ts := chatjournal.ParseTime(strings.TrimSpace(lastActRaw))
		rec.lastActivityTS = ts
		rec.LastActivityAt, rec.IdleSeconds, rec.LastActivityAgo = formatActivityAge(now, ts)

		if filter.SessionID == "" {
			if wantKind != "" && wantKind != "all" && rec.SessionKind != wantKind {
				continue
			}
			if wantBot != "" && !strings.EqualFold(rec.BotID, wantBot) && !strings.EqualFold(rec.BotSlug, wantBot) {
				continue
			}
			if wantProj != "" && rec.ProjectID != wantProj {
				continue
			}
			if wantWS != "" && rec.WorkspaceID != wantWS {
				continue
			}
			if filter.RunningOnly && !rec.IsRunning {
				continue
			}
			if filter.ActiveOnly {
				recent := rec.IdleSeconds != nil && *rec.IdleSeconds <= activeSessionWindowSeconds
				if !rec.IsRunning && rec.QueuedCount == 0 && !recent {
					continue
				}
			}
			if filter.UpdatedWithinSeconds > 0 {
				if rec.IdleSeconds == nil || *rec.IdleSeconds > filter.UpdatedWithinSeconds {
					continue
				}
			}
		}
		matched = append(matched, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].IsRunning != matched[j].IsRunning {
			return matched[i].IsRunning
		}
		if !matched[i].lastActivityTS.Equal(matched[j].lastActivityTS) {
			return matched[i].lastActivityTS.After(matched[j].lastActivityTS)
		}
		return matched[i].ID < matched[j].ID
	})

	total := len(matched)
	if filter.Limit > 0 && len(matched) > filter.Limit {
		matched = matched[:filter.Limit]
	}
	return matched, total, nil
}

type collabTrajectoryItem struct {
	Sequence        int64          `json:"sequence"`
	ItemID          string         `json:"item_id"`
	TurnItemID      string         `json:"turn_item_id,omitempty"`
	Kind            string         `json:"kind"`
	Role            string         `json:"role,omitempty"`
	LifecycleState  string         `json:"lifecycle_state,omitempty"`
	ProducerAgentID string         `json:"producer_agent_id,omitempty"`
	CreatedAt       string         `json:"created_at,omitempty"`
	AgeSeconds      *int64         `json:"age_seconds,omitempty"`
	AgeAgo          string         `json:"age_ago,omitempty"`
	Text            string         `json:"text,omitempty"`
	Title           string         `json:"title,omitempty"`
	ToolName        string         `json:"tool_name,omitempty"`
	Command         string         `json:"command,omitempty"`
	FilePath        string         `json:"file_path,omitempty"`
	Status          string         `json:"status,omitempty"`
	Outcome         string         `json:"outcome,omitempty"`
	OutputHead      string         `json:"output_head,omitempty"`
	ExitCode        *int           `json:"exit_code,omitempty"`
	IsError         bool           `json:"is_error,omitempty"`
	Added           int            `json:"added,omitempty"`
	Removed         int            `json:"removed,omitempty"`
	Truncated       bool           `json:"truncated,omitempty"`
	TotalChars      int            `json:"total_chars,omitempty"`
	HasOutputBlob   bool           `json:"has_output_blob,omitempty"`
	Sender          map[string]any `json:"sender,omitempty"`
}

func (d *Daemon) handleBotCollabRead(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	params map[string]any,
) (any, error) {
	sessionID := firstArgString(params, "session_id", "target_session_id")
	if sessionID == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	view := strings.ToLower(strings.TrimSpace(firstArgString(params, "view")))
	if view == "" {
		view = "trajectory"
	}
	switch view {
	case "trajectory", "messages", "raw":
	default:
		return nil, invalidParamsErr(fmt.Errorf("invalid view %q (expected trajectory|messages|raw)", view))
	}
	limit := argInt(params, "limit")
	if limit <= 0 {
		limit = defaultChatReadLimit
	}
	if limit > maxChatReadLimit {
		limit = maxChatReadLimit
	}
	maxItemChars := argInt(params, "max_item_chars")
	if maxItemChars <= 0 {
		maxItemChars = defaultMaxItemChars
	}
	if maxItemChars > maxAllowedItemChars {
		maxItemChars = maxAllowedItemChars
	}
	beforeSeq := argInt64(params, "before_sequence")
	epoch := firstArgString(params, "epoch")
	budgetBytes := argInt(params, "budget_bytes")

	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()

	var sessionHeader *enrichedSessionSummary
	if list, _, qerr := d.queryEnrichedSessions(ctx, now, enrichedSessionFilter{
		SessionID:       sessionID,
		CallerSessionID: strings.TrimSpace(caller.SessionID),
		IncludeClosed:   true,
	}); qerr == nil && len(list) > 0 {
		s := list[0]
		sessionHeader = &s
	}

	if view == "raw" {
		page, perr := svc.HistoryPage(ctx, chat.HistoryPageRequest{
			SessionID:      sessionID,
			Epoch:          epoch,
			BeforeSequence: beforeSeq,
			Limit:          limit,
			BudgetBytes:    budgetBytes,
		})
		if perr != nil {
			return nil, mapChatError(perr)
		}
		nextBefore := page.BeforeSequence
		if len(page.Items) > 0 {
			nextBefore = minItemSequence(page.Items)
		}
		return map[string]any{
			"server_now":           chatjournal.FormatTime(now),
			"view":                 view,
			"session":              sessionHeader,
			"epoch":                page.Epoch,
			"head_cursor":          page.HeadCursor,
			"before_sequence":      page.BeforeSequence,
			"next_before_sequence": nextBefore,
			"has_more_before":      page.HasMoreBefore,
			"items":                page.Items,
			"latest_turn":          page.LatestTurn,
			"subagent_roster":      page.SubagentRoster,
			"outline":              page.Outline,
		}, nil
	}

	kindFilter := parseKindFilterCSV(firstArgString(params, "kinds"))
	if len(kindFilter) == 0 && view == "messages" {
		kindFilter = map[string]bool{string(chatjournal.ItemKindMessage): true}
	}

	var (
		firstPage  chatjournal.HistoryPage
		collected  []chatjournal.Item
		hasMore    bool
		oldestSeen int64
		cursor     = beforeSeq
	)
	const maxFilterPages = 5
	maxPages := 1
	if len(kindFilter) > 0 {
		maxPages = maxFilterPages
	}
	for pageIdx := 0; pageIdx < maxPages; pageIdx++ {
		reqLimit := limit
		if len(kindFilter) > 0 && reqLimit < maxChatReadLimit {
			reqLimit = min(maxChatReadLimit, max(limit*2, 60))
		}
		page, perr := svc.HistoryPage(ctx, chat.HistoryPageRequest{
			SessionID:      sessionID,
			Epoch:          epoch,
			BeforeSequence: cursor,
			Limit:          reqLimit,
			BudgetBytes:    budgetBytes,
		})
		if perr != nil {
			return nil, mapChatError(perr)
		}
		if pageIdx == 0 {
			firstPage = page
		}
		if len(page.Items) > 0 {
			pageMin := minItemSequence(page.Items)
			if oldestSeen == 0 || pageMin < oldestSeen {
				oldestSeen = pageMin
			}
			var pageMatched []chatjournal.Item
			for _, it := range page.Items {
				if len(kindFilter) == 0 || kindFilter[strings.ToLower(string(it.Kind))] {
					pageMatched = append(pageMatched, it)
				}
			}
			if len(pageMatched) > 0 {
				collected = append(pageMatched, collected...)
			}
		}
		hasMore = page.HasMoreBefore
		if len(kindFilter) == 0 || len(collected) >= limit || !page.HasMoreBefore || page.BeforeSequence <= 0 {
			break
		}
		if page.BeforeSequence == cursor {
			break
		}
		cursor = page.BeforeSequence
	}

	if len(collected) > limit {
		collected = collected[len(collected)-limit:]
		hasMore = true
	}
	nextBefore := oldestSeen
	if len(collected) > 0 {
		nextBefore = minItemSequence(collected)
	}
	if nextBefore == 0 {
		nextBefore = firstPage.BeforeSequence
	}

	blobSet := d.lookupItemsWithOutputBlob(ctx, sessionID, firstPage.Epoch, collected)
	normalized := make([]collabTrajectoryItem, 0, len(collected))
	for _, it := range collected {
		normalized = append(normalized, normalizeTrajectoryItem(it, now, maxItemChars, blobSet[it.ItemID]))
	}
	return map[string]any{
		"server_now":           chatjournal.FormatTime(now),
		"view":                 view,
		"session":              sessionHeader,
		"epoch":                firstPage.Epoch,
		"head_cursor":          firstPage.HeadCursor,
		"before_sequence":      firstPage.BeforeSequence,
		"next_before_sequence": nextBefore,
		"has_more_before":      hasMore,
		"items":                normalized,
	}, nil
}

func minItemSequence(items []chatjournal.Item) int64 {
	if len(items) == 0 {
		return 0
	}
	minSeq := items[0].Sequence
	for _, it := range items[1:] {
		if it.Sequence < minSeq {
			minSeq = it.Sequence
		}
	}
	return minSeq
}

func parseKindFilterCSV(raw string) map[string]bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	out := make(map[string]bool)
	for _, part := range strings.Split(trimmed, ",") {
		if k := strings.ToLower(strings.TrimSpace(part)); k != "" {
			out[k] = true
		}
	}
	return out
}

func (d *Daemon) lookupItemsWithOutputBlob(
	ctx context.Context,
	sessionID, epoch string,
	items []chatjournal.Item,
) map[string]bool {
	out := make(map[string]bool)
	if len(items) == 0 || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(epoch) == "" {
		return out
	}
	db, err := d.readOnlyDB(ctx)
	if err != nil || db == nil {
		return out
	}
	placeholders := make([]string, 0, len(items))
	args := make([]any, 0, len(items)+2)
	args = append(args, sessionID, epoch)
	for _, it := range items {
		placeholders = append(placeholders, "?")
		args = append(args, it.ItemID)
	}
	query := fmt.Sprintf(
		`SELECT item_id FROM chat_items
		 WHERE session_id = ? AND epoch = ?
		   AND output_blob IS NOT NULL AND length(output_blob) > 0
		   AND item_id IN (%s)`,
		strings.Join(placeholders, ","),
	)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil && id != "" {
			out[id] = true
		}
	}
	return out
}

func normalizeTrajectoryItem(
	it chatjournal.Item,
	now time.Time,
	maxChars int,
	dbHasBlob bool,
) collabTrajectoryItem {
	createdISO, ageSec, ageAgo := formatActivityAge(now, it.CreatedAt)
	out := collabTrajectoryItem{
		Sequence:        it.Sequence,
		ItemID:          it.ItemID,
		TurnItemID:      it.TurnItemID,
		Kind:            string(it.Kind),
		Role:            it.Role,
		LifecycleState:  it.LifecycleState,
		ProducerAgentID: it.ProducerAgentID,
		CreatedAt:       createdISO,
		AgeSeconds:      ageSec,
		AgeAgo:          ageAgo,
		HasOutputBlob:   dbHasBlob || len(it.OutputBlob) > 0,
	}

	var payload map[string]any
	if raw := strings.TrimSpace(it.PayloadJSON); raw != "" {
		_ = json.Unmarshal([]byte(raw), &payload)
	}
	if payload == nil {
		return out
	}

	if argBool(payload, "output_truncated") {
		out.HasOutputBlob = true
	}

	switch it.Kind {
	case chatjournal.ItemKindMessage:
		rawText := firstArgString(payload, "text", "message", "body")
		out.Text, out.Truncated, out.TotalChars = truncateRunes(rawText, maxChars)
		if sender, ok := payload["sender"].(map[string]any); ok && len(sender) > 0 {
			out.Sender = sender
		}
	case chatjournal.ItemKindToolCall:
		out.ToolName = firstArgString(payload, "tool_name", "toolName", "name")
		out.Title = firstArgString(payload, "title", "summary")
		out.FilePath = firstArgString(payload, "file_path", "filePath", "path")
		out.Status = firstArgString(payload, "status", "lifecycle_state")
		out.Command = extractToolCommand(payload)
		out.IsError = argBool(payload, "is_error")
		if ec, ok := payload["exit_code"].(float64); ok {
			v := int(ec)
			out.ExitCode = &v
		}
		rawOut := firstArgString(payload, "output", "text")
		out.OutputHead, out.Truncated, out.TotalChars = truncateRunes(rawOut, maxChars)
	case chatjournal.ItemKindDiff:
		out.FilePath = firstArgString(payload, "file_path", "filePath", "path")
		out.Title = firstArgString(payload, "title", "summary")
		out.Added = argInt(payload, "added")
		out.Removed = argInt(payload, "removed")
		rawText := firstArgString(payload, "diff_patch", "diff", "text")
		out.Text, out.Truncated, out.TotalChars = truncateRunes(rawText, maxChars)
	case chatjournal.ItemKindTurn:
		out.Outcome = firstArgString(payload, "outcome", "status")
		out.Title = firstArgString(payload, "title", "summary")
		if txt := firstArgString(payload, "text"); txt != "" {
			out.Text, out.Truncated, out.TotalChars = truncateRunes(txt, maxChars)
		}
	default:
		out.Title = firstArgString(payload, "title", "summary", "question", "subject")
		out.Status = firstArgString(payload, "status", "decision", "state")
		out.FilePath = firstArgString(payload, "file_path", "path")
		rawText := firstArgString(payload, "text", "body", "message", "description", "reason")
		out.Text, out.Truncated, out.TotalChars = truncateRunes(rawText, maxChars)
	}
	return out
}

func extractToolCommand(payload map[string]any) string {
	if cmd := firstArgString(payload, "command", "cmd"); cmd != "" {
		return cmd
	}
	rawInput, ok := payload["raw_input"].(map[string]any)
	if !ok {
		return ""
	}
	return firstArgString(rawInput, "command", "cmd", "script", "path")
}

func truncateRunes(s string, maxChars int) (string, bool, int) {
	if s == "" {
		return "", false, 0
	}
	total := utf8.RuneCountInString(s)
	if maxChars <= 0 || total <= maxChars {
		return s, false, total
	}
	count := 0
	for byteIdx := range s {
		if count == maxChars {
			return s[:byteIdx], true, total
		}
		count++
	}
	return s, false, total
}

func (d *Daemon) handleBotCollabItemOutput(ctx context.Context, params map[string]any) (any, error) {
	sessionID := firstArgString(params, "session_id")
	itemID := firstArgString(params, "item_id")
	if sessionID == "" || itemID == "" {
		return nil, invalidParamsErr(errors.New("session_id and item_id are required"))
	}
	maxBytes := argInt(params, "max_bytes")
	if maxBytes <= 0 {
		maxBytes = defaultItemOutputMaxBytes
	}
	if maxBytes > maxItemOutputMaxBytes {
		maxBytes = maxItemOutputMaxBytes
	}
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := svc.ReadItemOutput(ctx, chat.ItemOutputRequest{
		SessionID: sessionID,
		Epoch:     firstArgString(params, "epoch"),
		ItemID:    itemID,
	})
	if err != nil {
		return nil, mapChatError(err)
	}
	totalBytes := len(res.Output)
	output := res.Output
	truncated := false
	if totalBytes > maxBytes {
		output = chatjournal.TruncateUTF8(output, maxBytes)
		truncated = true
	}
	return map[string]any{
		"session_id":  res.SessionID,
		"epoch":       res.Epoch,
		"item_id":     res.ItemID,
		"found":       res.Found,
		"output":      output,
		"truncated":   truncated,
		"total_bytes": totalBytes,
	}, nil
}

func (d *Daemon) handleBotCollabSend(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	params map[string]any,
) (any, error) {
	rawMessage := firstArgString(params, "message", "text")
	if rawMessage == "" {
		return nil, invalidParamsErr(errors.New("message is required"))
	}
	targetSessionID := firstArgString(params, "target_session_id", "session_id")
	targetBotRef := firstArgString(params, "target_bot_id")
	targetChatID := firstArgString(params, "target_chat_id")
	messageID := firstArgString(params, "message_id")
	if targetSessionID == "" && targetBotRef == "" {
		return nil, invalidParamsErr(errors.New("target_session_id or target_bot_id is required"))
	}

	chatSvc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}

	var targetBot *bots.Bot
	createdBotSession := false

	if targetBotRef != "" {
		if err := d.requireBotsActive(); err != nil {
			return nil, err
		}
		botSvc, err := d.ensureBotsService(ctx)
		if err != nil {
			return nil, err
		}
		b, err := d.lookupBotByIDOrSlug(ctx, botSvc, targetBotRef)
		if err != nil {
			return nil, mapBotsError(err)
		}
		if b.Paused {
			return nil, rpcErr(rpcv1.CodeOperationConflict, fmt.Sprintf("target bot %q is paused", b.Slug))
		}
		targetBot = &b

		if targetSessionID != "" {
			if db, dberr := d.readOnlyDB(ctx); dberr == nil && db != nil {
				linked, ok := lookupBotForSession(ctx, db, targetSessionID)
				if !ok || linked.id != b.ID {
					return nil, invalidParamsErr(fmt.Errorf("target_session_id %q does not belong to bot %q", targetSessionID, b.Slug))
				}
			}
		} else {
			chatID := firstNonEmptyStr(targetChatID, "default")
			candidateSessID := formatBotSessionIDForControl(b.ID, chatID)
			if caller.SessionID != "" && candidateSessID == caller.SessionID {
				return nil, capDeniedErr("cannot send message to caller's own session")
			}
			snap, gerr := chatSvc.GetSession(ctx, candidateSessID)
			if gerr != nil || snap.Session.ClosedAt != nil || snap.Session.ClaimStatus == "closed" {
				rec, cerr := botSvc.CreateSession(ctx, rpcv1.BotSessionCreateParams{
					BotID:  b.ID,
					ChatID: chatID,
					IsHome: chatID == "default",
				})
				if cerr != nil {
					return nil, mapBotsError(cerr)
				}
				d.publishBotSessionChanged(b.ID, rec.SessionID, rec.ChatID)
				d.reopenBotSessionRuntime(rec.SessionID)
				targetSessionID = rec.SessionID
				createdBotSession = true
			} else {
				targetSessionID = candidateSessID
			}
		}
	} else {
		if caller.SessionID != "" && targetSessionID == caller.SessionID {
			return nil, capDeniedErr("cannot send message to caller's own session")
		}
		if db, dberr := d.readOnlyDB(ctx); dberr == nil && db != nil {
			if linked, ok := lookupBotForSession(ctx, db, targetSessionID); ok {
				if err := d.requireBotsActive(); err != nil {
					return nil, err
				}
				botSvc, berr := d.ensureBotsService(ctx)
				if berr != nil {
					return nil, berr
				}
				b, gerr := botSvc.GetBot(ctx, linked.id)
				if gerr != nil {
					return nil, mapBotsError(gerr)
				}
				if b.Paused {
					return nil, rpcErr(rpcv1.CodeOperationConflict, fmt.Sprintf("target bot %q is paused", b.Slug))
				}
				targetBot = &b
			}
		}
	}

	if caller.SessionID != "" && targetSessionID == caller.SessionID {
		return nil, capDeniedErr("cannot send message to caller's own session")
	}

	now := time.Now().UTC()
	fromKey := collabSenderKey(caller)
	nextHop, rollback, rerr := d.relayGuard().reserve(fromKey, targetSessionID, now)
	if rerr != nil {
		return nil, rerr
	}

	fullText, payloadJSON := d.buildAttributedMessage(ctx, caller, rawMessage, nextHop)
	sendReq := chat.SendRequest{
		SessionID:   targetSessionID,
		MessageID:   messageID,
		Text:        fullText,
		PayloadJSON: payloadJSON,
	}
	if targetBot != nil {
		agent := strings.TrimSpace(targetBot.Agent)
		if agent == "" {
			agent = "codex"
		}
		if createdBotSession {
			sendReq.TargetAgent = agent
			sendReq.Model = targetBot.Model
			sendReq.Effort = targetBot.Effort
			sendReq.RequestedPermission = delivery.InitialPermissionForProvider(
				agent, delivery.PermissionMode(targetBot.PermissionMode),
			)
		} else if snap, gerr := chatSvc.GetSession(ctx, targetSessionID); gerr == nil {
			if strings.TrimSpace(snap.Model) == "" {
				sendReq.Model = targetBot.Model
			}
			if strings.TrimSpace(snap.Effort) == "" {
				sendReq.Effort = targetBot.Effort
			}
		}
	}

	res, serr := chatSvc.Send(ctx, sendReq)
	if serr != nil {
		rollback()
		return nil, mapChatError(serr)
	}
	d.relayGuard().commitIncomingHop(targetSessionID, nextHop, now)

	out := map[string]any{
		"target_session_id": targetSessionID,
		"session_id":        res.SessionID,
		"epoch":             res.Epoch,
		"message_id":        res.MessageID,
		"admission":         res.Admission,
		"turn_running":      res.TurnRunning,
		"hop":               nextHop,
		"server_now":        chatjournal.FormatTime(now),
	}
	if targetBot != nil {
		out["target_bot_id"] = targetBot.ID
		out["target_bot_slug"] = targetBot.Slug
	}
	return out, nil
}

func collabSenderKey(caller mcpserver.CallerIdentity) string {
	if s := strings.TrimSpace(caller.SessionID); s != "" {
		return s
	}
	if s := strings.TrimSpace(caller.BotID); s != "" {
		return "bot:" + s
	}
	if s := strings.TrimSpace(caller.TokenID); s != "" {
		return "token:" + s
	}
	return "preset:" + string(caller.Preset)
}

func (d *Daemon) buildAttributedMessage(
	ctx context.Context,
	caller mcpserver.CallerIdentity,
	rawMessage string,
	hop int,
) (string, string) {
	var callerBot botLaunchRow
	hasCallerBot := false
	if db, err := d.readOnlyDB(ctx); err == nil && db != nil {
		if bid := strings.TrimSpace(caller.BotID); bid != "" {
			callerBot, hasCallerBot = loadBotLaunchRow(ctx, db, bid)
		}
		if !hasCallerBot && strings.TrimSpace(caller.SessionID) != "" {
			callerBot, hasCallerBot = lookupBotForSession(ctx, db, strings.TrimSpace(caller.SessionID))
		}
	}

	var header string
	senderMeta := map[string]any{
		"preset": string(caller.Preset),
		"hop":    hop,
	}
	if sessID := strings.TrimSpace(caller.SessionID); sessID != "" {
		senderMeta["session_id"] = sessID
		senderMeta["reply_to_session_id"] = sessID
	}

	if hasCallerBot || strings.TrimSpace(caller.BotID) != "" {
		botID := firstNonEmptyStr(callerBot.id, caller.BotID)
		botName := firstNonEmptyStr(callerBot.name, callerBot.slug, botID)
		senderMeta["kind"] = "bot"
		senderMeta["bot_id"] = botID
		if callerBot.slug != "" {
			senderMeta["bot_slug"] = callerBot.slug
		}
		senderMeta["bot_name"] = botName
		if sessID := strings.TrimSpace(caller.SessionID); sessID != "" {
			header = fmt.Sprintf(
				"[NeoWarp message from Bot %q (bot_id=%s, session_id=%s, hop=%d)]",
				botName, botID, sessID, hop,
			)
		} else {
			header = fmt.Sprintf("[NeoWarp message from Bot %q (bot_id=%s, hop=%d)]", botName, botID, hop)
		}
	} else if sessID := strings.TrimSpace(caller.SessionID); sessID != "" {
		senderMeta["kind"] = "session"
		header = fmt.Sprintf("[NeoWarp message from Session %s (hop=%d)]", sessID, hop)
	} else {
		senderMeta["kind"] = "control"
		header = fmt.Sprintf("[NeoWarp message from %s (hop=%d)]", caller.Preset, hop)
	}

	fullText := header + "\n" + rawMessage
	payloadBytes, _ := json.Marshal(map[string]any{
		"text":   fullText,
		"sender": senderMeta,
	})
	return fullText, string(payloadBytes)
}

func (d *Daemon) lookupBotByIDOrSlug(
	ctx context.Context,
	botSvc *botsservice.Service,
	ref string,
) (bots.Bot, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		return bots.Bot{}, bots.ErrBotNotFound
	}
	if b, err := botSvc.GetBot(ctx, trimmed); err == nil {
		return b, nil
	} else if !errors.Is(err, bots.ErrBotNotFound) {
		return bots.Bot{}, err
	}
	if db, dberr := d.readOnlyDB(ctx); dberr == nil && db != nil {
		var id string
		if db.QueryRowContext(
			ctx,
			`SELECT id FROM bots WHERE id = ? OR LOWER(slug) = LOWER(?) LIMIT 1`,
			trimmed, trimmed,
		).Scan(&id) == nil && strings.TrimSpace(id) != "" {
			return botSvc.GetBot(ctx, strings.TrimSpace(id))
		}
	}
	return bots.Bot{}, bots.ErrBotNotFound
}

func (d *Daemon) resolveTargetBotSessionIDForHandoff(ctx context.Context, targetBotRef, targetChatID string) string {
	trimmed := strings.TrimSpace(targetBotRef)
	if trimmed == "" {
		return ""
	}
	botID := trimmed
	if db := d.currentLazyDB(); db != nil {
		var id string
		if db.QueryRowContext(
			ctx,
			`SELECT id FROM bots WHERE id = ? OR LOWER(slug) = LOWER(?) LIMIT 1`,
			trimmed, trimmed,
		).Scan(&id) == nil && strings.TrimSpace(id) != "" {
			botID = strings.TrimSpace(id)
		}
	}
	return formatBotSessionIDForControl(botID, firstNonEmptyStr(targetChatID, "default"))
}

func formatBotSessionIDForControl(botID, chatID string) string {
	cleanBot := strings.TrimSpace(botID)
	cleanChat := strings.TrimSpace(chatID)
	if cleanChat == "" {
		cleanChat = "default"
	}
	prefix := "bot-" + cleanBot + "-"
	if strings.HasPrefix(cleanChat, prefix) {
		return cleanChat
	}
	return prefix + cleanChat
}

func argInt64(m map[string]any, key string) int64 {
	switch v := m[key].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}
