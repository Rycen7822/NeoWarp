package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultBotChatID        = "default"
	defaultBotMainChatTitle = "Main chat"
	maxBotSessionTitleRunes = 120
)

func (s *Service) CreateSession(ctx context.Context, params rpcv1.BotSessionCreateParams) (rpcv1.BotSessionRecord, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotSessionRecord{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, params.BotID)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	chatID, err := normalizeBotChatID(bot.ID, params.ChatID, true)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	isHome := chatID == defaultBotChatID || params.IsHome
	kind := "chat"
	if isHome {
		kind = "home"
	}
	sessionID := formatBotSessionID(bot.ID, chatID)

	title := sanitizeBotSessionTitle(params.Title)
	if title == "" {
		if isHome {
			title = defaultBotMainChatTitle
		} else {
			title = s.nextBotSessionTitle(ctx, bot.ID)
		}
	}

	wsDir := bots.EffectiveBotWorkingDir(bot.EnvID, bot.WorkingDir, bot.ID, bot.Folder)
	if _, isWSL := bots.ParseWSLDistro(bot.EnvID); isWSL {
		if strings.TrimSpace(bot.WorkingDir) == "" && wsDir != "" {
			bots.EnsureWSLBotWorkingDir(bot.EnvID, wsDir, bots.RuntimeEnvDiscoveryOptions{})
		}
		if wsDir == "" {
			wsDir = "."
		}
	} else if wsDir == "" {
		wsDir = strings.TrimSpace(params.WorkspaceDir)
	}
	if wsDir == "" {
		wsDir = "."
	}
	envID := strings.TrimSpace(bot.EnvID)
	provider := strings.TrimSpace(bot.Agent)
	if provider == "" {
		provider = "codex"
	}
	initialPerm := delivery.InitialPermissionForProvider(provider, delivery.PermissionMode(bot.PermissionMode))

	now := time.Now().UTC().Format(botScheduleTSFormat)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_sessions (
			id, env_id, workspace_dir, provider_kind, claim_status, title, created_at, updated_at
		) VALUES (?, ?, ?, ?, 'idle', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			env_id = excluded.env_id,
			workspace_dir = excluded.workspace_dir,
			title = CASE WHEN excluded.title <> '' THEN excluded.title ELSE chat_sessions.title END,
			provider_session_id = CASE WHEN chat_sessions.closed_at IS NOT NULL THEN '' ELSE chat_sessions.provider_session_id END,
			provider_handoff_json = CASE WHEN chat_sessions.closed_at IS NOT NULL THEN '' ELSE chat_sessions.provider_handoff_json END,
			closed_at = NULL,
			claim_status = CASE WHEN chat_sessions.claim_status = 'closed' THEN 'idle' ELSE chat_sessions.claim_status END,
			updated_at = excluded.updated_at`,
		sessionID, envID, wsDir, provider, title, now, now,
	); err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO chat_state (session_id, epoch, permission_mode, last_activity_at)
		VALUES (?, 'epoch-1', ?, ?)`,
		sessionID, string(initialPerm), now,
	); err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	isHomeInt := 0
	if isHome {
		isHomeInt = 1
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO bot_sessions (bot_id, chat_session_id, is_home, kind, last_activity_at, created_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(bot_id, chat_session_id) DO UPDATE SET
			is_home = CASE WHEN excluded.is_home = 1 THEN 1 ELSE bot_sessions.is_home END,
			kind = excluded.kind,
			last_activity_at = excluded.last_activity_at`,
		bot.ID, sessionID, isHomeInt, kind, now, now,
	); err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	if err := tx.Commit(); err != nil {
		return rpcv1.BotSessionRecord{}, err
	}

	return rpcv1.BotSessionRecord{
		BotID:          bot.ID,
		ChatID:         chatID,
		SessionID:      sessionID,
		Title:          title,
		IsHome:         isHome,
		Kind:           kind,
		LastActivityAt: now,
		CreatedAt:      now,
	}, nil
}

func (s *Service) ListSessions(ctx context.Context, params rpcv1.BotSessionListParams) ([]rpcv1.BotSessionRecord, error) {
	var targetBots []bots.Bot
	if cleanBot := strings.TrimSpace(params.BotID); cleanBot != "" {
		bot, err := s.manager.Get(ctx, cleanBot)
		if err != nil {
			return nil, err
		}
		targetBots = []bots.Bot{bot}
	} else {
		list, err := s.manager.List(ctx)
		if err != nil {
			return nil, err
		}
		targetBots = list
	}
	if len(targetBots) == 0 {
		return []rpcv1.BotSessionRecord{}, nil
	}

	botByID := make(map[string]bots.Bot, len(targetBots))
	byBot := make(map[string]map[string]rpcv1.BotSessionRecord, len(targetBots))
	for _, b := range targetBots {
		botByID[b.ID] = b
		byBot[b.ID] = make(map[string]rpcv1.BotSessionRecord)
	}

	if err := s.collectRegisteredBotSessions(ctx, params.BotID != "", targetBots, botByID, byBot); err != nil {
		return nil, err
	}
	if err := s.collectLegacyBotChatSessions(ctx, targetBots, byBot); err != nil {
		return nil, err
	}

	out := make([]rpcv1.BotSessionRecord, 0, len(targetBots))
	for _, b := range targetBots {
		sessMap := byBot[b.ID]
		if _, hasDefault := sessMap[defaultBotChatID]; !hasDefault && !s.hasClosedDefaultSession(ctx, b.ID) {
			sessMap[defaultBotChatID] = rpcv1.BotSessionRecord{
				BotID:     b.ID,
				ChatID:    defaultBotChatID,
				SessionID: formatBotSessionID(b.ID, defaultBotChatID),
				Title:     defaultBotMainChatTitle,
				IsHome:    true,
				Kind:      "home",
			}
		}
		botList := make([]rpcv1.BotSessionRecord, 0, len(sessMap))
		for _, rec := range sessMap {
			botList = append(botList, rec)
		}
		sort.Slice(botList, func(i, j int) bool {
			if botList[i].IsHome != botList[j].IsHome {
				return botList[i].IsHome
			}
			if botList[i].LastActivityAt != botList[j].LastActivityAt {
				return botList[i].LastActivityAt > botList[j].LastActivityAt
			}
			if botList[i].CreatedAt != botList[j].CreatedAt {
				return botList[i].CreatedAt > botList[j].CreatedAt
			}
			return botList[i].ChatID < botList[j].ChatID
		})
		out = append(out, botList...)
	}
	return out, nil
}

func (s *Service) RenameSession(ctx context.Context, params rpcv1.BotSessionRenameParams) (rpcv1.BotSessionRecord, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return rpcv1.BotSessionRecord{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, params.BotID)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	chatID, err := normalizeBotChatID(bot.ID, params.ChatID, false)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	title := sanitizeBotSessionTitle(params.Title)
	if title == "" {
		return rpcv1.BotSessionRecord{}, fmt.Errorf("%w: title is required", ErrInvalidArgument)
	}
	sessionID := formatBotSessionID(bot.ID, chatID)
	now := time.Now().UTC().Format(botScheduleTSFormat)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	defer func() { _ = tx.Rollback() }()

	res, err := tx.ExecContext(ctx, `
		UPDATE chat_sessions SET title = ?, updated_at = ?
		WHERE id = ? AND closed_at IS NULL`,
		title, now, sessionID,
	)
	if err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return rpcv1.BotSessionRecord{}, ErrSessionNotFound
	}
	_, _ = tx.ExecContext(ctx, `
		UPDATE bot_sessions SET last_activity_at = ?
		WHERE bot_id = ? AND chat_session_id = ?`,
		now, bot.ID, sessionID,
	)
	var createdAt string
	_ = tx.QueryRowContext(ctx, `SELECT created_at FROM chat_sessions WHERE id = ?`, sessionID).Scan(&createdAt)
	if err := tx.Commit(); err != nil {
		return rpcv1.BotSessionRecord{}, err
	}
	isHome := chatID == defaultBotChatID
	kind := "chat"
	if isHome {
		kind = "home"
	}
	return rpcv1.BotSessionRecord{
		BotID:          bot.ID,
		ChatID:         chatID,
		SessionID:      sessionID,
		Title:          title,
		IsHome:         isHome,
		Kind:           kind,
		LastActivityAt: now,
		CreatedAt:      createdAt,
	}, nil
}

func (s *Service) hasClosedDefaultSession(ctx context.Context, botID string) bool {
	var count int
	err := s.db.QueryRowContext(
		ctx,
		`SELECT COUNT(1) FROM chat_sessions WHERE id = ? AND closed_at IS NOT NULL`,
		formatBotSessionID(botID, defaultBotChatID),
	).Scan(&count)
	return err == nil && count > 0
}

func (s *Service) DeleteSession(ctx context.Context, params rpcv1.BotSessionDeleteParams) (string, error) {
	if strings.TrimSpace(params.BotID) == "" {
		return "", fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	bot, err := s.manager.Get(ctx, params.BotID)
	if err != nil {
		return "", err
	}
	chatID, err := normalizeBotChatID(bot.ID, params.ChatID, false)
	if err != nil {
		return "", err
	}
	sessionID := formatBotSessionID(bot.ID, chatID)

	now := time.Now().UTC().Format(botScheduleTSFormat)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer func() { _ = tx.Rollback() }()

	resBS, err := tx.ExecContext(ctx, `
		DELETE FROM bot_sessions WHERE bot_id = ? AND chat_session_id = ?`,
		bot.ID, sessionID,
	)
	if err != nil {
		return "", err
	}
	if chatID == defaultBotChatID {
		if _, err := tx.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id = ?`, sessionID); err != nil {
			return "", err
		}
		wsDir := strings.TrimSpace(bot.Folder)
		if wsDir == "" {
			wsDir = "."
		}
		provider := strings.TrimSpace(bot.Agent)
		if provider == "" {
			provider = "codex"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_sessions (
				id, workspace_dir, provider_kind, claim_status, title, created_at, updated_at, closed_at
			) VALUES (?, ?, ?, 'closed', ?, ?, ?, ?)`,
			sessionID, wsDir, provider, defaultBotMainChatTitle, now, now, now,
		); err != nil {
			return "", err
		}
	} else {
		resCS, err := tx.ExecContext(ctx, `
			UPDATE chat_sessions
			SET claim_status = 'closed', closed_at = ?, provider_session_id = '',
			    provider_handoff_json = '', updated_at = ?
			WHERE id = ? AND closed_at IS NULL`,
			now, now, sessionID,
		)
		if err != nil {
			return "", err
		}
		affBS, _ := resBS.RowsAffected()
		affCS, _ := resCS.RowsAffected()
		if affBS == 0 && affCS == 0 {
			return "", ErrSessionNotFound
		}
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	return sessionID, nil
}

func (s *Service) collectRegisteredBotSessions(
	ctx context.Context,
	singleBot bool,
	targetBots []bots.Bot,
	botByID map[string]bots.Bot,
	byBot map[string]map[string]rpcv1.BotSessionRecord,
) error {
	query := `
		SELECT bs.bot_id, bs.chat_session_id, bs.is_home, bs.kind,
		       COALESCE(cs.title, ''),
		       COALESCE(NULLIF(st.last_activity_at, ''), NULLIF(bs.last_activity_at, ''), cs.updated_at, bs.created_at),
		       COALESCE(NULLIF(cs.created_at, ''), bs.created_at)
		FROM bot_sessions bs
		JOIN chat_sessions cs ON cs.id = bs.chat_session_id
		LEFT JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.closed_at IS NULL
		  AND bs.kind IN ('home', 'chat')`
	var args []any
	if singleBot && len(targetBots) == 1 {
		query += ` AND bs.bot_id = ?`
		args = append(args, targetBots[0].ID)
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			botID, sessID, kind, title, lastAct, createdAt string
			isHomeInt                                      int
		)
		if err := rows.Scan(&botID, &sessID, &isHomeInt, &kind, &title, &lastAct, &createdAt); err != nil {
			return err
		}
		bot, ok := botByID[botID]
		if !ok {
			continue
		}
		chatID := extractBotChatID(bot.ID, sessID)
		if chatID == "" || strings.HasPrefix(chatID, "group-") {
			continue
		}
		isHome := isHomeInt == 1 || chatID == defaultBotChatID
		byBot[bot.ID][chatID] = rpcv1.BotSessionRecord{
			BotID:          bot.ID,
			ChatID:         chatID,
			SessionID:      sessID,
			Title:          resolveBotSessionDisplayTitle(bot.Name, chatID, title, isHome),
			IsHome:         isHome,
			Kind:           kind,
			LastActivityAt: lastAct,
			CreatedAt:      createdAt,
		}
	}
	return rows.Err()
}

func (s *Service) collectLegacyBotChatSessions(
	ctx context.Context,
	targetBots []bots.Bot,
	byBot map[string]map[string]rpcv1.BotSessionRecord,
) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT cs.id, COALESCE(cs.title, ''),
		       COALESCE(NULLIF(st.last_activity_at, ''), cs.updated_at, cs.created_at),
		       cs.created_at
		FROM chat_sessions cs
		LEFT JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.closed_at IS NULL AND cs.id LIKE 'bot-%'`)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var sessID, title, lastAct, createdAt string
		if err := rows.Scan(&sessID, &title, &lastAct, &createdAt); err != nil {
			return err
		}
		bot, chatID, ok := matchBotForLegacySession(targetBots, sessID)
		if !ok || chatID == "" || strings.HasPrefix(chatID, "group-") {
			continue
		}
		if _, exists := byBot[bot.ID][chatID]; exists {
			continue
		}
		isHome := chatID == defaultBotChatID
		kind := "chat"
		if isHome {
			kind = "home"
		}
		byBot[bot.ID][chatID] = rpcv1.BotSessionRecord{
			BotID:          bot.ID,
			ChatID:         chatID,
			SessionID:      sessID,
			Title:          resolveBotSessionDisplayTitle(bot.Name, chatID, title, isHome),
			IsHome:         isHome,
			Kind:           kind,
			LastActivityAt: lastAct,
			CreatedAt:      createdAt,
		}
	}
	return rows.Err()
}

func (s *Service) nextBotSessionTitle(ctx context.Context, botID string) string {
	used := make(map[string]bool)
	rows, err := s.db.QueryContext(ctx, `
		SELECT COALESCE(cs.title, '')
		FROM bot_sessions bs
		JOIN chat_sessions cs ON cs.id = bs.chat_session_id
		WHERE bs.bot_id = ? AND cs.closed_at IS NULL`,
		botID,
	)
	if err == nil {
		for rows.Next() {
			var t string
			if rows.Scan(&t) == nil && strings.TrimSpace(t) != "" {
				used[strings.ToLower(strings.TrimSpace(t))] = true
			}
		}
		_ = rows.Close()
	}
	for n := 2; n < 10000; n++ {
		cand := "Session " + strconv.Itoa(n)
		if !used[strings.ToLower(cand)] {
			return cand
		}
	}
	return "Session " + randomSessionHex()
}

func formatBotSessionID(botID, chatID string) string {
	return "bot-" + strings.TrimSpace(botID) + "-" + strings.TrimSpace(chatID)
}

func extractBotChatID(botID, sessionID string) string {
	prefix := "bot-" + strings.TrimSpace(botID) + "-"
	if chatID, ok := strings.CutPrefix(strings.TrimSpace(sessionID), prefix); ok {
		return strings.TrimSpace(chatID)
	}
	return strings.TrimSpace(sessionID)
}

func matchBotForLegacySession(targetBots []bots.Bot, sessionID string) (bots.Bot, string, bool) {
	var best bots.Bot
	bestChat := ""
	bestLen := -1
	for _, b := range targetBots {
		prefix := "bot-" + b.ID + "-"
		if chatID, ok := strings.CutPrefix(sessionID, prefix); ok && len(b.ID) > bestLen {
			best = b
			bestChat = strings.TrimSpace(chatID)
			bestLen = len(b.ID)
		}
	}
	return best, bestChat, bestLen >= 0
}

func normalizeBotChatID(botID, raw string, allowGenerate bool) (string, error) {
	clean := strings.TrimSpace(raw)
	if clean == "" {
		if !allowGenerate {
			return "", fmt.Errorf("%w: chat_id is required", ErrInvalidArgument)
		}
		return "s-" + randomSessionHex(), nil
	}
	if stripped, ok := strings.CutPrefix(clean, "bot-"+strings.TrimSpace(botID)+"-"); ok {
		clean = strings.TrimSpace(stripped)
	}
	if clean == "" || len(clean) > 64 || clean == "." || clean == ".." || strings.HasPrefix(clean, "group-") {
		return "", fmt.Errorf("%w: invalid chat_id %q", ErrInvalidArgument, raw)
	}
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.') {
			return "", fmt.Errorf("%w: invalid chat_id %q", ErrInvalidArgument, raw)
		}
	}
	return clean, nil
}

func sanitizeBotSessionTitle(raw string) string {
	clean := strings.Join(strings.Fields(strings.TrimSpace(raw)), " ")
	runes := []rune(clean)
	if len(runes) > maxBotSessionTitleRunes {
		clean = strings.TrimSpace(string(runes[:maxBotSessionTitleRunes]))
	}
	return clean
}

func resolveBotSessionDisplayTitle(botName, chatID, title string, isHome bool) string {
	clean := strings.TrimSpace(title)
	if isHome {
		if clean == "" || strings.EqualFold(clean, defaultBotMainChatTitle) ||
			(strings.TrimSpace(botName) != "" && strings.EqualFold(clean, strings.TrimSpace(botName))) {
			return defaultBotMainChatTitle
		}
		return clean
	}
	if clean != "" {
		return clean
	}
	return chatID
}

func randomSessionHex() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%08x", time.Now().UnixNano()&0xffffffff)
	}
	return hex.EncodeToString(b[:])
}

func (s *Service) closeChatSessionRows(ctx context.Context, sessions []rpcv1.BotSessionRecord) {
	if len(sessions) == 0 {
		return
	}
	now := time.Now().UTC().Format(botScheduleTSFormat)
	for _, sess := range sessions {
		if strings.TrimSpace(sess.SessionID) == "" {
			continue
		}
		_, _ = s.db.ExecContext(ctx, `
			UPDATE chat_sessions SET claim_status = 'closed', closed_at = ?, updated_at = ?
			WHERE id = ? AND closed_at IS NULL`,
			now, now, sess.SessionID,
		)
	}
}

func (s *Service) syncIdleEmptyBotSessions(ctx context.Context, bot bots.Bot) {
	if s == nil || s.db == nil || strings.TrimSpace(bot.ID) == "" {
		return
	}
	provider := strings.TrimSpace(bot.Agent)
	if provider == "" {
		provider = "codex"
	}
	perm := delivery.InitialPermissionForProvider(provider, delivery.PermissionMode(bot.PermissionMode))
	now := time.Now().UTC().Format(botScheduleTSFormat)
	legacyPrefix := "bot-" + bot.ID + "-%"

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, `
		SELECT cs.id, st.epoch, st.context_boundary
		FROM chat_sessions cs
		JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.closed_at IS NULL
		  AND cs.claim_status <> 'closed'
		  AND cs.provider_session_id = ''
		  AND cs.provider_handoff_json = ''
		  AND st.active_turn_item_id = ''
		  AND (
			EXISTS (SELECT 1 FROM bot_sessions bs WHERE bs.bot_id = ? AND bs.chat_session_id = cs.id)
			OR cs.id LIKE ?
		  )`,
		bot.ID, legacyPrefix,
	)
	if err != nil {
		return
	}
	type candidate struct {
		id              string
		epoch           string
		contextBoundary int64
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if rows.Scan(&c.id, &c.epoch, &c.contextBoundary) == nil {
			candidates = append(candidates, c)
		}
	}
	_ = rows.Close()

	for _, c := range candidates {
		pristine, perr := handoff.IsPristineSessionTx(
			ctx, tx, c.id, c.epoch, c.contextBoundary, "", handoff.ProviderHandoffRecord{}, "",
		)
		if perr != nil || !pristine {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_sessions SET provider_kind = ?, updated_at = ? WHERE id = ?`,
			provider, now, c.id,
		); err != nil {
			return
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE chat_state SET permission_mode = ?, last_activity_at = ? WHERE session_id = ?`,
			string(perm), now, c.id,
		); err != nil {
			return
		}
	}
	_ = tx.Commit()
}

func (s *Service) syncBotSessionsWorkEnv(ctx context.Context, bot bots.Bot, envChanged bool) {
	if s == nil || s.db == nil || strings.TrimSpace(bot.ID) == "" {
		return
	}
	wsDir := bots.EffectiveBotWorkingDir(bot.EnvID, bot.WorkingDir, bot.ID, bot.Folder)
	if _, isWSL := bots.ParseWSLDistro(bot.EnvID); isWSL && strings.TrimSpace(bot.WorkingDir) == "" && wsDir != "" {
		bots.EnsureWSLBotWorkingDir(bot.EnvID, wsDir, bots.RuntimeEnvDiscoveryOptions{})
	}
	if wsDir == "" {
		wsDir = "."
	}
	now := time.Now().UTC().Format(botScheduleTSFormat)
	legacyPrefix := "bot-" + bot.ID + "-%"
	query := `
		UPDATE chat_sessions
		SET env_id = ?, workspace_dir = ?, updated_at = ?
		WHERE closed_at IS NULL
		  AND claim_status <> 'closed'
		  AND (
			EXISTS (SELECT 1 FROM bot_sessions bs WHERE bs.bot_id = ? AND bs.chat_session_id = chat_sessions.id)
			OR id LIKE ?
		  )`
	if envChanged {
		query = `
		UPDATE chat_sessions
		SET env_id = ?, workspace_dir = ?, provider_session_id = '', updated_at = ?
		WHERE closed_at IS NULL
		  AND claim_status <> 'closed'
		  AND (
			EXISTS (SELECT 1 FROM bot_sessions bs WHERE bs.bot_id = ? AND bs.chat_session_id = chat_sessions.id)
			OR id LIKE ?
		  )`
	}
	_, _ = s.db.ExecContext(ctx, query, strings.TrimSpace(bot.EnvID), wsDir, now, bot.ID, legacyPrefix)
}
