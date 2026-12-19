package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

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
	now := formatTimeNow()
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

	now := formatTimeNow()
	if _, _, err := triggers.ValidateBotRoutineCadence(scheduleExpr, now); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}
	if params.Enabled {
		if err := triggers.ValidateEnabledRoutineCount(enabledOthers + 1); err != nil {
			return rpcv1.BotScheduleRecord{}, err
		}
	}

	ceiling := strings.TrimSpace(params.PermissionCeiling)
	if ceiling == "" {
		ceiling = "L2"
	}
	wake := integrationsv1.DefaultOSWakePolicy()
	wake.RequireLocalAuth = true
	wake.WakeMechanism = integrationsv1.WakeNone
	confirmedBy := strings.TrimSpace(params.ConfirmedBy)
	if params.OptInConfirmed {
		if confirmedBy == "" {
			confirmedBy = "owner"
		}
		wake.OptInConfirmed = true
		wake.ConfirmedBy = confirmedBy
		wake.ConfirmedAt = now
	}

	spec := integrationsv1.TriggerSpec{
		TriggerID:         triggerID,
		WorkspaceID:       bot.ID,
		Kind:              integrationsv1.TriggerSchedule,
		Enabled:           params.Enabled,
		Schedule:          scheduleExpr,
		PermissionCeiling: ceiling,
		WakePolicy:        wake,
		CreatedAt:         now,
	}
	if err := s.dispatcher.Register(ctx, spec); err != nil {
		return rpcv1.BotScheduleRecord{}, err
	}

	nextEntry := scheduleEntry{
		TriggerID:           triggerID,
		BotID:               bot.ID,
		Name:                name,
		Schedule:            scheduleExpr,
		Prompt:              prevCopy.Prompt,
		Enabled:             params.Enabled,
		OptInConfirmed:      params.OptInConfirmed,
		ConfirmedBy:         confirmedBy,
		ConsecutiveFailures: prevCopy.ConsecutiveFailures,
		AutoDisabled:        prevCopy.AutoDisabled,
		LastRunAt:           prevCopy.LastRunAt,
	}
	if params.Enabled {
		nextEntry.ConsecutiveFailures = 0
		nextEntry.AutoDisabled = false
	}
	nextRunAt := computeScheduleNextRunAt(triggerID, scheduleExpr, nextEntry.Enabled, now)
	if err := s.upsertScheduleRow(ctx, nextEntry, nextRunAt, now); err != nil {
		if existed {
			_ = s.dispatcher.Register(ctx, prevCopy.toTriggerSpec(now))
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

func (s *Service) onScheduledTrigger(ev triggers.TriggerEvent) error {
	if s.isSuspended() {
		return nil
	}
	s.schedMu.Lock()
	entry, ok := s.schedules[ev.TriggerID]
	dispCtx := s.dispCtx
	if !ok || !entry.Enabled || dispCtx == nil {
		s.schedMu.Unlock()
		return nil
	}
	botID := entry.BotID
	s.schedMu.Unlock()

	runCtx, cancel := context.WithTimeout(dispCtx, 10*time.Second)
	defer cancel()
	bot, err := s.manager.Get(runCtx, botID)
	if err != nil {
		s.recordScheduleOutcome(runCtx, ev.TriggerID, err)
		return err
	}
	_, runErr := s.executeLookAround(runCtx, bot, rpcv1.BotLookAroundRunParams{
		BotID:     bot.ID,
		Scheduled: true,
	}, ev.TriggerID)
	if runErr != nil {
		s.recordScheduleOutcome(runCtx, ev.TriggerID, runErr)
	}
	return runErr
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
	now := formatTimeNow()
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
		_ = s.dispatcher.Register(ctx, entryCopy.toTriggerSpec(now))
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
	now := formatTimeNow()
	entry := scheduleEntry{
		TriggerID: triggerID,
		BotID:     botID,
		Name:      cleanName,
		Schedule:  strings.TrimSpace(scheduleExpr),
		Prompt:    prompt,
		Enabled:   false,
	}
	if err := s.dispatcher.Register(ctx, entry.toTriggerSpec(now)); err != nil {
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
	return prevCopy.toRecord(formatTimeNow()), nil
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
	now := formatTimeNow()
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

	pausedReason := ""
	if snapshot.AutoDisabled {
		pausedReason = "auto_disabled"
	}
	enabledInt := 0
	if snapshot.Enabled {
		enabledInt = 1
	}
	nextRun := computeScheduleNextRunAt(snapshot.TriggerID, snapshot.Schedule, snapshot.Enabled, now)
	var nextArg any
	if nextRun != "" {
		nextArg = nextRun
	}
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
	enabledInt := 0
	if entry.Enabled {
		enabledInt = 1
	}
	pausedReason := ""
	if entry.AutoDisabled {
		pausedReason = "auto_disabled"
	}
	var nextArg any
	if nextRunAt != "" {
		nextArg = nextRunAt
	}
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

func (e scheduleEntry) toTriggerSpec(now time.Time) integrationsv1.TriggerSpec {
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
		PermissionCeiling: "L2",
		WakePolicy:        wake,
		CreatedAt:         now,
	}
}

func (e scheduleEntry) toRecord(now time.Time) rpcv1.BotScheduleRecord {
	return rpcv1.BotScheduleRecord{
		TriggerID:           e.TriggerID,
		BotID:               e.BotID,
		Name:                e.Name,
		Schedule:            e.Schedule,
		Enabled:             e.Enabled,
		NextRunAt:           computeScheduleNextRunAt(e.TriggerID, e.Schedule, e.Enabled, now),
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
