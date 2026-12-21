package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/importexport"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/triggers"
	"github.com/Rycen7822/NeoWarp/protocol/integrationsv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type scheduleEntry struct {
	TriggerID           string
	BotID               string
	Name                string
	Schedule            string
	Prompt              string
	Enabled             bool
	OptInConfirmed      bool
	ConfirmedBy         string
	ConsecutiveFailures int
	AutoDisabled        bool
	LastRunAt           time.Time
	LastSessionID       string
}

// ScheduleSetRequest configures, updates, or removes one persisted bot schedule.
type ScheduleSetRequest struct {
	rpcv1.BotScheduleSetParams
	PermissionCeiling string `json:"permission_ceiling,omitempty"`
}

func (s *Service) stopDispatcher(ctx context.Context) {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()
	s.stopDispatcherLocked(ctx)
}

func (s *Service) stopDispatcherLocked(ctx context.Context) {
	s.schedMu.Lock()
	cancel := s.dispCancel
	s.dispCancel = nil
	s.dispCtx = nil
	s.schedMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if s.dispatcher != nil {
		_ = s.dispatcher.Stop(ctx)
	}
}

func (s *Service) startDispatcherLocked(ctx context.Context) error {
	if s.dispatcher == nil {
		return nil
	}
	s.schedMu.Lock()
	if s.dispCancel == nil {
		dispCtx, cancel := context.WithCancel(context.Background())
		s.dispCtx = dispCtx
		s.dispCancel = cancel
	}
	s.schedMu.Unlock()
	return s.dispatcher.Start(ctx)
}

func (s *Service) hasEnabledSchedulesLocked() bool {
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	for _, entry := range s.schedules {
		if entry.Enabled {
			return true
		}
	}
	return false
}

// ListSchedules returns sorted schedule records filtered optionally by botID or slug.
func (s *Service) ListSchedules(ctx context.Context, botID string) (rpcv1.BotScheduleListResult, error) {
	filterBotID := strings.TrimSpace(botID)
	if filterBotID != "" {
		if bot, err := s.manager.Get(ctx, filterBotID); err == nil {
			filterBotID = bot.ID
		}
	}
	now := time.Now().UTC()
	s.schedMu.Lock()
	entries := make([]scheduleEntry, 0, len(s.schedules))
	for _, entry := range s.schedules {
		if filterBotID != "" && entry.BotID != filterBotID {
			continue
		}
		entries = append(entries, *entry)
	}
	s.schedMu.Unlock()

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].TriggerID < entries[j].TriggerID
	})
	out := make([]rpcv1.BotScheduleRecord, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.toRecord(now))
	}
	return rpcv1.BotScheduleListResult{Schedules: out}, nil
}

// SetSchedule creates, updates, enables, disables, or removes a bot schedule
// and reconciles the trigger dispatcher lifecycle with zero idle workers.
func (s *Service) SetSchedule(ctx context.Context, params ScheduleSetRequest) (rpcv1.BotScheduleRecord, error) {
	triggerID := strings.TrimSpace(params.TriggerID)
	if triggerID == "" {
		return rpcv1.BotScheduleRecord{}, fmt.Errorf("%w: trigger_id is required", ErrInvalidArgument)
	}
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()

	if params.Remove {
		return s.removeScheduleLocked(ctx, triggerID)
	}
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotScheduleRecord{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, strings.TrimSpace(params.BotID))
	if err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}

	s.schedMu.Lock()
	prev, existed := s.schedules[triggerID]
	var prevCopy scheduleEntry
	if existed {
		prevCopy = *prev
	}
	enabledOthers := 0
	for id, entry := range s.schedules {
		if id != triggerID && entry.Enabled {
			enabledOthers++
		}
	}
	s.schedMu.Unlock()

	if existed && prevCopy.BotID != bot.ID {
		return rpcv1.BotScheduleRecord{}, fmt.Errorf("%w: trigger_id belongs to another bot", ErrOperationConflict)
	}

	name := strings.TrimSpace(params.Name)
	if name == "" && existed {
		name = prevCopy.Name
	}
	if name == "" {
		name = triggerID
	}
	scheduleExpr := strings.TrimSpace(params.Schedule)
	if scheduleExpr == "" && existed {
		scheduleExpr = prevCopy.Schedule
	}
	if scheduleExpr == "" {
		return rpcv1.BotScheduleRecord{}, fmt.Errorf("%w: schedule is required", ErrInvalidArgument)
	}

	now := time.Now().UTC()
	if _, _, err := triggers.ValidateBotRoutineCadence(scheduleExpr, now); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}
	if params.Enabled {
		if err := triggers.ValidateEnabledRoutineCount(enabledOthers + 1); err != nil {
			return rpcv1.BotScheduleRecord{}, err
		}
	}

	confirmedBy := strings.TrimSpace(params.ConfirmedBy)
	if params.OptInConfirmed && confirmedBy == "" {
		confirmedBy = "owner"
	}
	prompt := strings.TrimSpace(params.Prompt)
	if prompt == "" && existed {
		prompt = prevCopy.Prompt
	}
	nextEntry := scheduleEntry{
		TriggerID:           triggerID,
		BotID:               bot.ID,
		Name:                name,
		Schedule:            scheduleExpr,
		Prompt:              prompt,
		Enabled:             params.Enabled,
		OptInConfirmed:      params.OptInConfirmed,
		ConfirmedBy:         confirmedBy,
		ConsecutiveFailures: prevCopy.ConsecutiveFailures,
		AutoDisabled:        prevCopy.AutoDisabled,
		LastRunAt:           prevCopy.LastRunAt,
		LastSessionID:       prevCopy.LastSessionID,
	}
	if params.Enabled {
		nextEntry.ConsecutiveFailures = 0
		nextEntry.AutoDisabled = false
	}
	if err := s.dispatcher.Register(ctx, nextEntry.toTriggerSpec(now, params.PermissionCeiling)); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}
	nextRunAt := computeScheduleNextRunAt(triggerID, scheduleExpr, nextEntry.Enabled, now)
	if err := s.upsertScheduleRow(ctx, nextEntry, nextRunAt, now); err != nil {
		if existed {
			_ = s.dispatcher.Register(ctx, prevCopy.toTriggerSpec(now, ""))
		} else {
			_ = s.dispatcher.Unregister(ctx, triggerID)
		}
		return rpcv1.BotScheduleRecord{}, err
	}

	s.schedMu.Lock()
	s.schedules[triggerID] = &nextEntry
	s.schedMu.Unlock()

	if nextEntry.Enabled && !s.isSuspended() {
		if err := s.startDispatcherLocked(ctx); err != nil {
			return rpcv1.BotScheduleRecord{}, err
		}
	} else if !s.hasEnabledSchedulesLocked() {
		s.stopDispatcherLocked(ctx)
	}
	return nextEntry.toRecord(now), nil
}

// RunSchedule executes a configured bot schedule immediately in an automation session.
func (s *Service) RunSchedule(ctx context.Context, triggerID string) (rpcv1.BotScheduleRunResult, error) {
	cleanID := strings.TrimSpace(triggerID)
	if cleanID == "" {
		return rpcv1.BotScheduleRunResult{}, fmt.Errorf("%w: trigger_id is required", ErrInvalidArgument)
	}
	s.schedMu.Lock()
	entry, ok := s.schedules[cleanID]
	var entryCopy scheduleEntry
	if ok {
		entryCopy = *entry
	}
	s.schedMu.Unlock()
	if !ok {
		return rpcv1.BotScheduleRunResult{}, ErrNotFound
	}
	bot, err := s.manager.Get(ctx, entryCopy.BotID)
	if err != nil {
		return rpcv1.BotScheduleRunResult{}, err
	}
	if bot.Paused {
		return rpcv1.BotScheduleRunResult{}, fmt.Errorf("%w: bot is paused", ErrOperationConflict)
	}
	return s.runScheduleNow(ctx, bot, entryCopy, false)
}

func (s *Service) onScheduledTrigger(ev triggers.TriggerEvent) error {
	if s.isSuspended() {
		return nil
	}
	s.schedMu.Lock()
	entry, ok := s.schedules[ev.TriggerID]
	dispCtx := s.dispCtx
	var entryCopy scheduleEntry
	if ok {
		entryCopy = *entry
	}
	if !ok || !entry.Enabled || dispCtx == nil {
		s.schedMu.Unlock()
		return nil
	}
	s.schedMu.Unlock()

	runCtx, cancel := context.WithTimeout(dispCtx, 30*time.Second)
	defer cancel()
	bot, err := s.manager.Get(runCtx, entryCopy.BotID)
	if err != nil {
		s.recordScheduleOutcome(runCtx, ev.TriggerID, err)
		return err
	}
	_, runErr := s.runScheduleNow(runCtx, bot, entryCopy, true)
	return runErr
}

func (s *Service) runScheduleNow(
	ctx context.Context,
	bot bots.Bot,
	entry scheduleEntry,
	scheduled bool,
) (rpcv1.BotScheduleRunResult, error) {
	now := time.Now().UTC()
	nowStr := now.Format(botScheduleTSFormat)
	prompt := strings.TrimSpace(entry.Prompt)
	if s.turnRunner == nil || prompt == "" {
		res, err := s.executeLookAround(ctx, bot, rpcv1.BotLookAroundRunParams{
			BotID:     bot.ID,
			Scheduled: scheduled,
		}, entry.TriggerID)
		if err != nil {
			if scheduled {
				s.recordScheduleOutcome(ctx, entry.TriggerID, err)
			}
			return rpcv1.BotScheduleRunResult{}, err
		}
		return rpcv1.BotScheduleRunResult{
			TriggerID: entry.TriggerID,
			BotID:     bot.ID,
			SessionID: res.SessionID,
			Status:    res.Status,
			RanAt:     res.RanAt,
		}, nil
	}

	chatID := "sched-" + randomSessionHex()
	title := strings.TrimSpace(entry.Name)
	if title == "" {
		title = "Scheduled run"
	}
	sess, err := s.CreateSession(ctx, rpcv1.BotSessionCreateParams{
		BotID:        bot.ID,
		ChatID:       chatID,
		Title:        title,
		WorkspaceDir: bot.Folder,
	})
	if err != nil {
		s.recordScheduleOutcome(ctx, entry.TriggerID, err)
		return rpcv1.BotScheduleRunResult{}, err
	}
	res, runErr := s.turnRunner(ctx, BotTurnRequest{
		Bot:       bot,
		SessionID: sess.SessionID,
		Title:     sess.Title,
		Prompt:    prompt,
		Kind:      "automation",
	})
	s.recordScheduleOutcome(ctx, entry.TriggerID, runErr)
	if runErr != nil {
		return rpcv1.BotScheduleRunResult{
			TriggerID: entry.TriggerID,
			BotID:     bot.ID,
			SessionID: sess.SessionID,
			ChatID:    sess.ChatID,
			Status:    "failed",
			RanAt:     nowStr,
		}, runErr
	}
	sessID := firstNonEmptyStr(res.SessionID, sess.SessionID)
	s.schedMu.Lock()
	if cur, exists := s.schedules[entry.TriggerID]; exists {
		cur.LastSessionID = sessID
		cur.LastRunAt = now
	}
	s.schedMu.Unlock()
	return rpcv1.BotScheduleRunResult{
		TriggerID: entry.TriggerID,
		BotID:     bot.ID,
		SessionID: sessID,
		ChatID:    sess.ChatID,
		Status:    "started",
		RanAt:     nowStr,
	}, nil
}

func (s *Service) hydrateSchedules(ctx context.Context) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, bot_id, name, schedule_expr, prompt, enabled, consecutive_failures, paused_reason
		FROM bot_schedules
		ORDER BY id ASC`)
	if err != nil {
		return
	}
	defer func() { _ = rows.Close() }()
	now := time.Now().UTC()
	for rows.Next() {
		var e scheduleEntry
		var enabledInt int
		var pausedReason string
		if scanErr := rows.Scan(
			&e.TriggerID, &e.BotID, &e.Name, &e.Schedule, &e.Prompt,
			&enabledInt, &e.ConsecutiveFailures, &pausedReason,
		); scanErr != nil {
			continue
		}
		e.Enabled = enabledInt == 1
		e.AutoDisabled = pausedReason == "auto_disabled"
		if e.Enabled {
			e.OptInConfirmed = true
			e.ConfirmedBy = "owner"
		}
		entryCopy := e
		s.schedules[e.TriggerID] = &entryCopy
		_ = s.dispatcher.Register(ctx, entryCopy.toTriggerSpec(now, ""))
	}
}

func (s *Service) registerDisabledImportedSchedule(
	ctx context.Context,
	botID, name, scheduleExpr, prompt string,
) error {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()

	triggerID := newServiceID("sched")
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		cleanName = "imported-schedule"
	}
	now := time.Now().UTC()
	entry := scheduleEntry{
		TriggerID: triggerID,
		BotID:     botID,
		Name:      cleanName,
		Schedule:  strings.TrimSpace(scheduleExpr),
		Prompt:    prompt,
		Enabled:   false,
	}
	if err := s.dispatcher.Register(ctx, entry.toTriggerSpec(now, "")); err != nil {
		return err
	}
	if err := s.upsertScheduleRow(ctx, entry, "", now); err != nil {
		_ = s.dispatcher.Unregister(ctx, triggerID)
		return err
	}
	s.schedMu.Lock()
	s.schedules[triggerID] = &entry
	s.schedMu.Unlock()
	return nil
}

func (s *Service) removeScheduleLocked(ctx context.Context, triggerID string) (rpcv1.BotScheduleRecord, error) {
	s.schedMu.Lock()
	prev, ok := s.schedules[triggerID]
	var prevCopy scheduleEntry
	if ok {
		prevCopy = *prev
	}
	s.schedMu.Unlock()
	if !ok {
		return rpcv1.BotScheduleRecord{}, triggers.ErrTriggerNotFound
	}
	if err := s.dispatcher.Unregister(ctx, triggerID); err != nil && !errors.Is(err, triggers.ErrTriggerNotFound) {
		return rpcv1.BotScheduleRecord{}, err
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM bot_schedules WHERE id = ?`, triggerID); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}
	s.schedMu.Lock()
	delete(s.schedules, triggerID)
	s.schedMu.Unlock()
	if !s.hasEnabledSchedulesLocked() {
		s.stopDispatcherLocked(ctx)
	}
	prevCopy.Enabled = false
	return prevCopy.toRecord(time.Now().UTC()), nil
}

func (s *Service) removeBotSchedules(ctx context.Context, botID string) {
	s.dispOpMu.Lock()
	defer s.dispOpMu.Unlock()

	s.schedMu.Lock()
	var ids []string
	for id, entry := range s.schedules {
		if entry.BotID == botID {
			ids = append(ids, id)
		}
	}
	s.schedMu.Unlock()

	for _, id := range ids {
		_ = s.dispatcher.Unregister(ctx, id)
		_, _ = s.db.ExecContext(ctx, `DELETE FROM bot_schedules WHERE id = ?`, id)
		s.schedMu.Lock()
		delete(s.schedules, id)
		s.schedMu.Unlock()
	}
	if !s.hasEnabledSchedulesLocked() {
		s.stopDispatcherLocked(ctx)
	}
}

func (s *Service) recordScheduleOutcome(ctx context.Context, triggerID string, runErr error) {
	now := time.Now().UTC()
	s.schedMu.Lock()
	entry, ok := s.schedules[triggerID]
	if !ok {
		s.schedMu.Unlock()
		return
	}
	nextFailures, autoPause := triggers.RecordRoutineOutcome(entry.ConsecutiveFailures, runErr)
	entry.ConsecutiveFailures = nextFailures
	entry.LastRunAt = now
	if autoPause {
		entry.Enabled = false
		entry.AutoDisabled = true
	}
	snapshot := *entry
	s.schedMu.Unlock()

	nextRun := computeScheduleNextRunAt(snapshot.TriggerID, snapshot.Schedule, snapshot.Enabled, now)
	enabledInt, pausedReason, nextArg := scheduleRowState(snapshot.Enabled, snapshot.AutoDisabled, nextRun)
	_, _ = s.db.ExecContext(ctx, `
		UPDATE bot_schedules
		SET enabled = ?, paused_reason = ?, consecutive_failures = ?,
		    last_run_at = ?, next_run_at = ?, updated_at = ?
		WHERE id = ?`,
		enabledInt, pausedReason, snapshot.ConsecutiveFailures,
		now.Format(botScheduleTSFormat), nextArg, now.Format(botScheduleTSFormat), snapshot.TriggerID,
	)
}

func (s *Service) upsertScheduleRow(
	ctx context.Context,
	entry scheduleEntry,
	nextRunAt string,
	now time.Time,
) error {
	enabledInt, pausedReason, nextArg := scheduleRowState(entry.Enabled, entry.AutoDisabled, nextRunAt)
	ts := now.Format(botScheduleTSFormat)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO bot_schedules (
			id, bot_id, name, schedule_expr, prompt, enabled,
			paused_reason, consecutive_failures, next_run_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			schedule_expr = excluded.schedule_expr,
			prompt = excluded.prompt,
			enabled = excluded.enabled,
			paused_reason = excluded.paused_reason,
			consecutive_failures = excluded.consecutive_failures,
			next_run_at = excluded.next_run_at,
			updated_at = excluded.updated_at`,
		entry.TriggerID, entry.BotID, entry.Name, entry.Schedule, entry.Prompt,
		enabledInt, pausedReason, entry.ConsecutiveFailures, nextArg, ts, ts,
	)
	return err
}

func (s *Service) exportBotSchedules(botID string) []importexport.PackageSchedule {
	s.schedMu.Lock()
	var entries []scheduleEntry
	for _, entry := range s.schedules {
		if entry.BotID == botID {
			entries = append(entries, *entry)
		}
	}
	s.schedMu.Unlock()
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].TriggerID < entries[j].TriggerID
	})
	out := make([]importexport.PackageSchedule, 0, len(entries))
	for _, e := range entries {
		out = append(out, importexport.PackageSchedule{
			Name:     e.Name,
			Schedule: e.Schedule,
			Prompt:   e.Prompt,
			Disabled: true,
		})
	}
	return out
}

func scheduleRowState(enabled, autoDisabled bool, nextRunAt string) (int, string, any) {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	pausedReason := ""
	if autoDisabled {
		pausedReason = "auto_disabled"
	}
	var nextArg any
	if nextRunAt != "" {
		nextArg = nextRunAt
	}
	return enabledInt, pausedReason, nextArg
}

func (e scheduleEntry) toTriggerSpec(now time.Time, ceiling string) integrationsv1.TriggerSpec {
	ceiling = strings.TrimSpace(ceiling)
	if ceiling == "" {
		ceiling = "L2"
	}
	wake := integrationsv1.DefaultOSWakePolicy()
	wake.RequireLocalAuth = true
	wake.WakeMechanism = integrationsv1.WakeNone
	if e.OptInConfirmed {
		confirmedBy := strings.TrimSpace(e.ConfirmedBy)
		if confirmedBy == "" {
			confirmedBy = "owner"
		}
		wake.OptInConfirmed = true
		wake.ConfirmedBy = confirmedBy
		wake.ConfirmedAt = now
	}
	return integrationsv1.TriggerSpec{
		TriggerID:         e.TriggerID,
		WorkspaceID:       e.BotID,
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           e.Enabled,
		Schedule:          e.Schedule,
		PermissionCeiling: ceiling,
		WakePolicy:        wake,
		CreatedAt:         now,
	}
}

func (e scheduleEntry) toRecord(now time.Time) rpcv1.BotScheduleRecord {
	lastRun := ""
	if !e.LastRunAt.IsZero() {
		lastRun = e.LastRunAt.UTC().Format(botScheduleTSFormat)
	}
	return rpcv1.BotScheduleRecord{
		TriggerID:           e.TriggerID,
		BotID:               e.BotID,
		Name:                e.Name,
		Schedule:            e.Schedule,
		Prompt:              e.Prompt,
		Enabled:             e.Enabled,
		NextRunAt:           computeScheduleNextRunAt(e.TriggerID, e.Schedule, e.Enabled, now),
		LastRunAt:           lastRun,
		LastSessionID:       e.LastSessionID,
		ConsecutiveFailures: e.ConsecutiveFailures,
		AutoDisabled:        e.AutoDisabled,
	}
}

func computeScheduleNextRunAt(triggerID, expr string, enabled bool, now time.Time) string {
	if !enabled || strings.TrimSpace(expr) == "" {
		return ""
	}
	sched, err := triggers.ParseSchedule(expr)
	if err != nil {
		return ""
	}
	nextAt, _, ok := sched.NextWithSpread(triggerID, now)
	if !ok {
		return ""
	}
	return triggers.ShownNextRunAt(nextAt, now).UTC().Format(botScheduleTSFormat)
}
