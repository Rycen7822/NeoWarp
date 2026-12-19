package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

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
	d.server.Register(rpcv1.MethodChatSessionCreate, d.handleChatSessionCreate)
	d.server.Register(rpcv1.MethodChatSessionList, d.handleChatSessionList)
	d.server.Register(rpcv1.MethodChatSessionGet, d.handleChatSessionGet)
	d.server.Register(rpcv1.MethodChatSessionClose, d.handleChatSessionClose)
	d.server.Register(rpcv1.MethodChatSessionSend, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchChatSend(ctx, raw, false)
	})
	d.server.Register(rpcv1.MethodChatSessionSteer, func(ctx context.Context, raw json.RawMessage) (any, error) {
		return d.dispatchChatSend(ctx, raw, true)
	})
	d.server.Register(rpcv1.MethodChatSessionStop, d.handleChatSessionStop)
	d.server.Register(rpcv1.MethodChatSessionRewind, d.handleChatSessionRewind)
	d.server.Register(rpcv1.MethodChatSessionFork, d.handleChatSessionFork)
	d.server.Register(rpcv1.MethodChatSessionHandoff, d.handleChatSessionHandoff)
	d.server.Register(rpcv1.MethodChatHistoryPage, d.handleChatHistoryPage)
	d.server.Register(rpcv1.MethodChatQueueList, d.handleChatQueueList)
	d.server.Register(rpcv1.MethodChatQueueEdit, d.handleChatQueueEdit)
	d.server.Register(rpcv1.MethodChatQueueReorder, d.handleChatQueueReorder)
	d.server.Register(rpcv1.MethodChatQueueRemove, d.handleChatQueueRemove)
	d.server.Register(rpcv1.MethodChatQueueSendAll, d.handleChatQueueSendAll)
	d.server.Register(rpcv1.MethodChatQueueResume, d.handleChatQueueResume)
	d.server.Register(rpcv1.MethodChatModelsList, d.handleChatModelsList)
	d.server.Register(rpcv1.MethodChatAttachmentUpload, d.handleChatAttachmentUpload)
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

func (d *Daemon) handleChatSessionCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.CreateSessionRequest
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.CreateSession(ctx, params)
	})
}

func (d *Daemon) handleChatSessionList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.ListSessionsRequest
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		sessions, err := svc.ListSessions(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"sessions": sessions}, nil
	})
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

func (d *Daemon) dispatchChatSend(ctx context.Context, raw json.RawMessage, forceSteer bool) (any, error) {
	var params chat.SendRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	params.ForceSteer = forceSteer
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.Send(ctx, params)
	})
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

func (d *Daemon) handleChatSessionRewind(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.RewindRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.ItemID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and item_id are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.RewindSession(ctx, params)
	})
}

func (d *Daemon) handleChatSessionFork(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.ForkRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SourceSessionID) == "" ||
		strings.TrimSpace(params.ThroughItemID) == "" {
		return nil, invalidParamsErr(errors.New("source_session_id and through_item_id are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.ForkSession(ctx, params)
	})
}

func (d *Daemon) handleChatSessionHandoff(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.HandoffRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.TargetAgent) == "" {
		return nil, invalidParamsErr(errors.New("session_id and target_agent are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.HandoffSession(ctx, params)
	})
}

func (d *Daemon) handleChatHistoryPage(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.HistoryPageRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.HistoryPage(ctx, params)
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

func (d *Daemon) handleChatQueueEdit(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.EditQueueCardRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.MessageID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and message_id are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.EditQueueCard(ctx, params)
	})
}

func (d *Daemon) handleChatQueueReorder(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.ReorderQueueRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		len(params.MessageIDs) == 0 {
		return nil, invalidParamsErr(errors.New("session_id and message_ids are required"))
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
	var params chat.RemoveQueueCardRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.MessageID) == "" {
		return nil, invalidParamsErr(errors.New("session_id and message_id are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rev, err := svc.RemoveQueueCard(ctx, params)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "message_id": params.MessageID, "queue_revision": rev}, nil
	})
}

func (d *Daemon) handleChatQueueSendAll(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.SendAllQueueRequest
	if err := json.Unmarshal(raw, &params); err != nil ||
		strings.TrimSpace(params.SessionID) == "" ||
		strings.TrimSpace(params.ExpectedRevision) == "" {
		return nil, invalidParamsErr(errors.New("session_id and expected_revision are required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.SendAllQueue(ctx, params)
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

func (d *Daemon) handleChatModelsList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params chat.ListModelsRequest
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.AgentKind) == "" {
		return nil, invalidParamsErr(errors.New("agent_kind is required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.ListModels(ctx, params)
	})
}

func (d *Daemon) handleChatAttachmentUpload(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ChatAttachmentUploadParams
	if err := json.Unmarshal(raw, &params); err != nil {
		return nil, invalidParamsErr(err)
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.UploadAttachment(ctx, params)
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

func newDaemonID(prefix string) string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(raw[:]))
}
