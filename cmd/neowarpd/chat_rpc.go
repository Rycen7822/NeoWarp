package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	bothome "github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/chat"
	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func chatTopic(sessionID string) string {
	return "chat:" + strings.TrimSpace(sessionID)
}

func (d *Daemon) ensureChatService(ctx context.Context) (*chat.Service, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.chatSvc != nil {
		return d.chatSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	svc, err := chat.NewService(chat.ServiceOptions{
		DB:                 db,
		AttachmentsDir:     filepath.Join(d.cfg.DataDir, "chat-attachments"),
		RepoRoot:           d.opts.RepoRoot,
		EnableLiveAdapters: d.opts.EnableLiveAdapters,
		AdapterFactory:     d.opts.AdapterFactory,
		CatalogProbe:       d.opts.CatalogProbe,
		RevertProvider:     d.opts.RevertProvider,
		ResolveSessionLaunch: func(
			rctx context.Context,
			sess chatjournal.Session,
			providerKind string,
		) chat.SessionLaunchOverrides {
			return d.resolveBotSessionLaunch(rctx, db, sess, providerKind)
		},
		EmitWireEvent: func(sessionID string, event chatjournal.WireEvent) {
			if d.server == nil {
				return
			}
			_ = d.server.NotifyTopic(chatTopic(sessionID), rpcv1.MethodChatEvent, map[string]any{
				"session_id": sessionID,
				"event":      event,
			})
		},
	})
	if err != nil {
		return nil, err
	}
	d.chatSvc = svc
	return svc, nil
}

func (d *Daemon) withChatService(ctx context.Context, fn func(*chat.Service) (any, error)) (any, error) {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := fn(svc)
	if err != nil {
		return nil, mapChatError(err)
	}
	return res, nil
}

func decodeSessionID(raw json.RawMessage) (string, error) {
	var params struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return "", invalidParamsErr(errors.New("session_id is required"))
	}
	return params.SessionID, nil
}

func decodeSessionEpoch(raw json.RawMessage) (string, string, error) {
	var params struct {
		SessionID string `json:"session_id"`
		Epoch     string `json:"epoch,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return "", "", invalidParamsErr(errors.New("session_id is required"))
	}
	return params.SessionID, params.Epoch, nil
}

func (d *Daemon) registerChatMethods() {
	withChat := d.withChatService
	d.server.Register(rpcv1.MethodChatSessionCreate, rpcHandler(withChat, (*chat.Service).CreateSession))
	d.server.Register(rpcv1.MethodChatSessionList, rpcOptWrapHandler(withChat, "sessions", (*chat.Service).ListSessions))
	d.server.Register(rpcv1.MethodChatSessionGet, d.handleChatSessionGet)
	d.server.Register(rpcv1.MethodChatSessionClose, d.handleChatSessionClose)
	d.server.Register(rpcv1.MethodChatSessionSend, d.chatSendHandler(false))
	d.server.Register(rpcv1.MethodChatSessionSteer, d.chatSendHandler(true))
	d.server.Register(rpcv1.MethodChatSessionStop, d.handleChatSessionStop)
	d.server.Register(rpcv1.MethodChatSessionRewind, rpcHandler(withChat, (*chat.Service).RewindSession))
	d.server.Register(rpcv1.MethodChatSessionFork, rpcHandler(withChat, (*chat.Service).ForkSession))
	d.server.Register(rpcv1.MethodChatSessionHandoff, rpcHandler(withChat, (*chat.Service).HandoffSession))
	d.server.Register(rpcv1.MethodChatHistoryPage, rpcHandler(withChat, (*chat.Service).HistoryPage))
	d.server.Register(rpcv1.MethodChatQueueList, d.handleChatQueueList)
	d.server.Register(rpcv1.MethodChatQueueEdit, rpcHandler(withChat, (*chat.Service).EditQueueCard))
	d.server.Register(rpcv1.MethodChatQueueReorder, d.handleChatQueueReorder)
	d.server.Register(rpcv1.MethodChatQueueRemove, d.handleChatQueueRemove)
	d.server.Register(rpcv1.MethodChatQueueSendAll, rpcHandler(withChat, (*chat.Service).SendAllQueue))
	d.server.Register(rpcv1.MethodChatQueueResume, d.handleChatQueueResume)
	d.server.Register(rpcv1.MethodChatModelsList, rpcHandler(withChat, (*chat.Service).ListModels))
	d.server.Register(rpcv1.MethodChatAttachmentUpload, rpcHandler(withChat, (*chat.Service).UploadAttachment))
	d.server.Register(rpcv1.MethodChatSubscribe, d.handleChatSubscribe)
	d.server.Register(rpcv1.MethodChatUnsubscribe, d.handleChatUnsubscribe)
}

// PublishChatDelta appends streaming text for a chat item into the session's
// 60ms coalescer and emits textAppend/toolOutputAppend frames to subscribed clients.
func (d *Daemon) PublishChatDelta(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, delta string,
) error {
	svc, err := d.ensureChatService(ctx)
	if err != nil {
		return err
	}
	if err := svc.PublishDelta(ctx, sessionID, epoch, itemID, kind, role, turnItemID, delta); err != nil {
		return mapChatError(err)
	}
	return nil
}

// FlushChatStream synchronously flushes buffered deltas for sessionID before lifecycle transitions.
func (d *Daemon) FlushChatStream(sessionID string) {
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	if svc != nil {
		svc.FlushStream(sessionID)
	}
}

func (d *Daemon) handleChatSessionGet(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.GetSession(ctx, sessionID)
	})
}

func (d *Daemon) handleChatSessionClose(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		if err := svc.CloseSession(ctx, sessionID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID}, nil
	})
}

func (d *Daemon) chatSendHandler(forceSteer bool) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams[chat.SendRequest](raw)
		if err != nil {
			return nil, err
		}
		params.ForceSteer = forceSteer
		return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
			return svc.Send(ctx, params)
		})
	}
}

func (d *Daemon) handleChatSessionStop(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		if err := svc.StopSession(ctx, sessionID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "paused": string(delivery.PauseStopped)}, nil
	})
}

func (d *Daemon) handleChatQueueList(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, explicitEpoch, err := decodeSessionEpoch(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.ListQueue(ctx, sessionID, explicitEpoch)
	})
}

func (d *Daemon) handleChatQueueReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.ReorderQueueRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rev, err := svc.ReorderQueue(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "queue_revision": rev}, nil
	})
}

func (d *Daemon) handleChatQueueRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.RemoveQueueCardRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rev, err := svc.RemoveQueueCard(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message_id": params.MessageID, "queue_revision": rev}, nil
	})
}

func (d *Daemon) handleChatQueueResume(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, explicitEpoch, err := decodeSessionEpoch(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rev, err := svc.ResumeQueue(ctx, sessionID, explicitEpoch)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "queue_revision": rev}, nil
	})
}

func (d *Daemon) handleChatSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		state, err := svc.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		topic := chatTopic(sessionID)
		if err := d.server.SubscribeConn(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
		svc.ResetStreamEncoder(sessionID)
		return map[string]any{
			"ok":                 true,
			"session_id":         sessionID,
			"topic":              topic,
			"epoch":              state.Epoch,
			"last_sequence":      state.LastSequence,
			"text_append":        true,
			"tool_output_append": true,
		}, nil
	})
}

func (d *Daemon) handleChatUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	topic := chatTopic(sessionID)
	if err := d.server.UnsubscribeConn(ctx, topic); err != nil {
		if errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	return map[string]any{"ok": true, "session_id": sessionID, "topic": topic}, nil
}

func mapChatError(err error) error {
	switch {
	case errors.Is(err, chat.ErrSourceNotFound),
		errors.Is(err, chatjournal.ErrNotFound),
		errors.Is(err, delivery.ErrNotFound),
		errors.Is(err, handoff.ErrNotFound),
		errors.Is(err, checkpoints.ErrInvalidTarget),
		errors.Is(err, attachments.ErrUploadNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, chat.ErrInvalidArgument),
		errors.Is(err, chatjournal.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidArgument),
		errors.Is(err, delivery.ErrInvalidPermissionMode),
		errors.Is(err, checkpoints.ErrInvalidArgument),
		errors.Is(err, handoff.ErrInvalidArgument),
		errors.Is(err, catalog.ErrInvalidArgument),
		errors.Is(err, attachments.ErrInvalidArgument),
		errors.Is(err, attachments.ErrUploadOffsetMismatch),
		errors.Is(err, attachments.ErrUploadIncomplete):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, attachments.ErrUploadSizeExceeded):
		return &rpcv1.Error{Code: rpcv1.CodeMessageTooLarge, Message: err.Error()}
	case errors.Is(err, chat.ErrStreamBackpressure),
		errors.Is(err, attachments.ErrTooManyUploads):
		return &rpcv1.Error{Code: rpcv1.CodeResourceExhausted, Message: err.Error()}
	case errors.Is(err, delivery.ErrPermissionWidening),
		errors.Is(err, delivery.ErrTargetLacksApprovals):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
	case errors.Is(err, delivery.ErrQueueRevisionMismatch),
		errors.Is(err, checkpoints.ErrStaleEpoch):
		return &rpcv1.Error{Code: rpcv1.CodeStaleRevision, Message: err.Error()}
	case errors.Is(err, handoff.ErrForkUnsupported):
		return &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: err.Error()}
	case errors.Is(err, chat.ErrSessionClosed),
		errors.Is(err, chatjournal.ErrReceiptConflict),
		errors.Is(err, delivery.ErrSteerRejected),
		errors.Is(err, delivery.ErrEditLeaseGone),
		errors.Is(err, delivery.ErrEditLeaseChanged),
		errors.Is(err, delivery.ErrEditLeaseExpired),
		errors.Is(err, delivery.ErrQueueEditLeaseActive),
		errors.Is(err, delivery.ErrPendingPromptBlocksSendAll),
		errors.Is(err, delivery.ErrHeldCardBlocksSendAll),
		errors.Is(err, delivery.ErrSessionStopping),
		errors.Is(err, delivery.ErrSendAllUnavailable),
		errors.Is(err, checkpoints.ErrWorkspaceBusy),
		errors.Is(err, checkpoints.ErrOutcomeUnknown),
		errors.Is(err, checkpoints.ErrCheckpointUnavailable),
		errors.Is(err, handoff.ErrActiveTurnMustSettle),
		errors.Is(err, handoff.ErrHandoffNotAccepted),
		errors.Is(err, handoff.ErrForkTurnActive),
		errors.Is(err, handoff.ErrForkContextUnconfirmed),
		errors.Is(err, attachments.ErrAttachmentExpired):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	default:
		return err
	}
}

type botLaunchRow struct {
	id                   string
	slug                 string
	name                 string
	agent                string
	folder               string
	allowWorkerApprovals bool
	templateID           string
}

func (d *Daemon) resolveBotSessionLaunch(
	ctx context.Context,
	db *sql.DB,
	sess chatjournal.Session,
	providerKind string,
) chat.SessionLaunchOverrides {
	if db == nil || d.botsSuspended.Load() {
		return chat.SessionLaunchOverrides{}
	}
	sessID := strings.TrimSpace(sess.ID)
	if sessID == "" {
		return chat.SessionLaunchOverrides{}
	}
	bot, ok := lookupBotForSession(ctx, db, sessID)
	if !ok {
		return chat.SessionLaunchOverrides{}
	}
	agent := strings.TrimSpace(providerKind)
	if agent == "" {
		agent = strings.TrimSpace(bot.agent)
	}
	folder := strings.TrimSpace(bot.folder)
	var soulText, memText string
	if folder != "" {
		if info, err := os.Stat(folder); err == nil && info.IsDir() {
			if raw, rerr := os.ReadFile(filepath.Join(folder, "SOUL.md")); rerr == nil {
				soulText = string(raw)
			}
			if raw, rerr := os.ReadFile(filepath.Join(folder, "MEMORY.md")); rerr == nil {
				memText = string(raw)
			}
			_ = bothome.WriteHome(folder, bothome.BotConfig{
				ID:                   bot.id,
				Slug:                 bot.slug,
				Name:                 bot.name,
				Agent:                bot.agent,
				AllowWorkerApprovals: bot.allowWorkerApprovals,
				TemplateID:           bot.templateID,
			}, soulText)
		} else {
			folder = ""
		}
	}
	botCLI := "neowarpd"
	if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
		botCLI = exe
	}
	instructions := bothome.BuildPreamble(bothome.PreambleInput{
		Name:   bot.name,
		Agent:  agent,
		BotCLI: botCLI,
		Soul:   soulText,
		Memory: memText,
	})
	return chat.SessionLaunchOverrides{
		CWD:          folder,
		Instructions: instructions,
		Env: map[string]string{
			"NEOWARP_BOT_CLI": botCLI,
			"NEOWARP_BOT_ID":  bot.id,
		},
	}
}

func lookupBotForSession(ctx context.Context, db *sql.DB, sessionID string) (botLaunchRow, bool) {
	var linkedBotID string
	_ = db.QueryRowContext(
		ctx,
		`SELECT bot_id FROM bot_chats WHERE session_id = ? LIMIT 1`,
		sessionID,
	).Scan(&linkedBotID)
	if strings.TrimSpace(linkedBotID) != "" {
		if bot, ok := loadBotLaunchRow(ctx, db, linkedBotID); ok {
			return bot, true
		}
	}
	if !strings.HasPrefix(sessionID, "bot-") {
		return botLaunchRow{}, false
	}
	rows, err := db.QueryContext(
		ctx,
		`SELECT id, slug, name, agent, folder, allow_worker_approvals, template_id FROM bots`,
	)
	if err != nil {
		return botLaunchRow{}, false
	}
	defer rows.Close()
	var best botLaunchRow
	bestLen := -1
	for rows.Next() {
		var r botLaunchRow
		var allowInt int
		if err := rows.Scan(&r.id, &r.slug, &r.name, &r.agent, &r.folder, &allowInt, &r.templateID); err != nil {
			continue
		}
		r.allowWorkerApprovals = allowInt != 0
		for _, candidate := range []string{strings.TrimSpace(r.id), strings.TrimSpace(r.slug)} {
			if candidate == "" {
				continue
			}
			prefix := "bot-" + candidate + "-"
			if strings.HasPrefix(sessionID, prefix) && len(candidate) > bestLen {
				best = r
				bestLen = len(candidate)
			}
		}
	}
	return best, bestLen >= 0
}

func loadBotLaunchRow(ctx context.Context, db *sql.DB, botID string) (botLaunchRow, bool) {
	var r botLaunchRow
	var allowInt int
	err := db.QueryRowContext(
		ctx,
		`SELECT id, slug, name, agent, folder, allow_worker_approvals, template_id FROM bots WHERE id = ? OR slug = ? LIMIT 1`,
		botID, botID,
	).Scan(&r.id, &r.slug, &r.name, &r.agent, &r.folder, &allowInt, &r.templateID)
	if err != nil {
		return botLaunchRow{}, false
	}
	r.allowWorkerApprovals = allowInt != 0
	return r, true
}
