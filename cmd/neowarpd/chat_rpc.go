package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/attachments"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/chat/procspawn"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/mcpserver"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func chatTopic(sessionID string) string {
	return "chat:" + strings.TrimSpace(sessionID)
}

func chatSubscriberTopic(sessionID string, conn *ipc.Conn) string {
	return fmt.Sprintf("chatsub:%s:%p", strings.TrimSpace(sessionID), conn)
}

type chatWireEventNotify struct {
	SessionID string                `json:"session_id"`
	Event     chatjournal.WireEvent `json:"event"`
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
	var readerDB *sql.DB
	if d.db != nil {
		readerDB, _ = d.db.ReaderDB()
	}
	svc, err := chat.NewService(chat.ServiceOptions{
		DB:                 db,
		ReaderDB:           readerDB,
		AttachmentsDir:     filepath.Join(d.cfg.DataDir, "chat-attachments"),
		RepoRoot:           d.opts.RepoRoot,
		EnableLiveAdapters: d.opts.EnableLiveAdapters,
		AdapterFactory:     d.opts.AdapterFactory,
		AgentHost:          d.agentMgr,
		HandoffDataDir:     d.cfg.DataDir,
		CatalogProbe:       d.opts.CatalogProbe,
		RevertProvider:     d.opts.RevertProvider,
		ResolveSessionLaunch: func(
			rctx context.Context,
			sess chatjournal.Session,
			providerKind string,
		) chat.SessionLaunchOverrides {
			return d.resolveBotSessionLaunch(rctx, db, sess, providerKind)
		},
		ResolveModelProbe: func(
			rctx context.Context,
			req chat.ListModelsRequest,
		) chat.ModelProbeOverrides {
			return d.resolveBotModelProbe(rctx, db, req)
		},
		ResolveMCPServers: func(
			rctx context.Context,
			sess chatjournal.Session,
			provider string,
		) []adapters.MCPServerSpec {
			return d.resolveSessionMCPServers(rctx, db, sess, provider)
		},
		OnSessionClosed: func(sessionID string) {
			if d.mcpSrv != nil {
				d.mcpSrv.RevokeSession(sessionID)
			}
			d.revokeExternalEdgeSession(sessionID)
			d.stopSwarmWatcher(sessionID)
			d.scheduleDBShrink(defaultIdleShrinkDelay)
		},
		OnSwarmToolObserved: func(sessionID string) {
			d.onSwarmToolObserved(sessionID)
		},
		OnProviderSessionBound: func(sessionID, _ string) {
			d.onProviderSessionBound(sessionID)
		},
		OnSessionTitleChanged: func(sessionID, title, source string) {
			if d.server != nil {
				_, _ = d.server.PublishEvent("chat", "chat.session.title_changed", map[string]any{
					"session_id": sessionID,
					"title":      title,
					"source":     source,
				})
			}
		},
		OnTurnFinalized: func() {
			d.scheduleDBShrink(defaultIdleShrinkDelay)
		},
		AllowQueueAutoDrain: func() bool {
			return !d.isHandoffDraining() && !d.draining.Load()
		},
		WSLRunningChecker: daemonWSLChecker{probe: projects.NewWSLProbe("", nil)},
	})
	if err != nil {
		return nil, err
	}
	d.chatSvc = svc
	d.scheduleDBShrink(defaultIdleShrinkDelay)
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
	d.scheduleDBShrink(defaultIdleShrinkDelay)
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

func guardedChatSessionHandler[P, R any](
	d *Daemon,
	sessionIDFn func(P) string,
	fn func(*chat.Service, context.Context, P) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams[P](raw)
		if err != nil {
			return nil, err
		}
		release, err := d.beginHandoffSessionOp(sessionIDFn(params))
		if err != nil {
			return nil, err
		}
		defer release()
		return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
			return fn(svc, ctx, params)
		})
	}
}

func (d *Daemon) registerChatMethods() {
	withChat := d.withChatService
	d.server.Register(rpcv1.MethodChatSessionCreate, d.handleChatSessionCreate)
	d.server.Register(rpcv1.MethodChatSessionList, rpcOptWrapHandler(withChat, "sessions", (*chat.Service).ListSessions))
	d.server.Register(rpcv1.MethodChatHarnessSessionsList, rpcHandler(withChat, (*chat.Service).ListHarnessSessions))
	d.server.Register(rpcv1.MethodChatSessionGet, d.handleChatSessionGet)
	d.server.Register(
		rpcv1.MethodChatSessionUpdate,
		guardedChatSessionHandler(d, func(p chat.UpdateSessionOptionsRequest) string { return p.SessionID }, (*chat.Service).UpdateSessionOptions),
	)
	d.server.Register(rpcv1.MethodChatSessionClose, d.handleChatSessionClose)
	d.server.Register(rpcv1.MethodChatSessionSend, d.chatSendHandler(false))
	d.server.Register(rpcv1.MethodChatSessionSteer, d.chatSendHandler(true))
	d.server.Register(rpcv1.MethodChatSessionStop, d.handleChatSessionStop)
	d.server.Register(
		rpcv1.MethodChatSessionRewind,
		guardedChatSessionHandler(d, func(p chat.RewindRequest) string { return p.SessionID }, (*chat.Service).RewindSession),
	)
	d.server.Register(rpcv1.MethodChatSessionFork, d.handleChatSessionFork)
	d.server.Register(rpcv1.MethodChatSessionHandoff, d.handleChatSessionHandoff)
	d.server.Register(rpcv1.MethodChatSessionClear, d.handleChatSessionClear)
	d.server.Register(
		rpcv1.MethodChatSessionCompact,
		guardedChatSessionHandler(d, func(p chat.CompactSessionRequest) string { return p.SessionID }, (*chat.Service).CompactSession),
	)
	d.server.Register(rpcv1.MethodChatHistoryPage, d.handleChatHistoryPage)
	d.server.Register(rpcv1.MethodChatItemOutput, d.handleChatItemOutput)
	d.server.Register(rpcv1.MethodChatQueueList, d.handleChatQueueList)
	d.server.Register(
		rpcv1.MethodChatQueueEdit,
		guardedChatSessionHandler(d, func(p chat.EditQueueCardRequest) string { return p.SessionID }, (*chat.Service).EditQueueCard),
	)
	d.server.Register(rpcv1.MethodChatQueueReorder, d.handleChatQueueReorder)
	d.server.Register(rpcv1.MethodChatQueueRemove, d.handleChatQueueRemove)
	d.server.Register(
		rpcv1.MethodChatQueueSteer,
		guardedChatSessionHandler(d, func(p chat.SteerQueuedCardRequest) string { return p.SessionID }, (*chat.Service).SteerQueuedCard),
	)
	d.server.Register(
		rpcv1.MethodChatQueueSendAll,
		guardedChatSessionHandler(d, func(p chat.SendAllQueueRequest) string { return p.SessionID }, (*chat.Service).SendAllQueue),
	)
	d.server.Register(rpcv1.MethodChatQueueResume, d.handleChatQueueResume)
	d.server.Register(rpcv1.MethodChatModelsList, rpcHandler(withChat, (*chat.Service).ListModels))
	d.server.Register(rpcv1.MethodChatCommandsList, rpcHandler(withChat, (*chat.Service).ListCommands))
	d.server.Register(
		rpcv1.MethodChatAttachmentUpload,
		guardedChatSessionHandler(d, func(p rpcv1.ChatAttachmentUploadParams) string { return p.SessionID }, (*chat.Service).UploadAttachment),
	)
	d.server.Register(rpcv1.MethodChatSubscribe, d.handleChatSubscribe)
	d.server.Register(rpcv1.MethodChatUnsubscribe, d.handleChatUnsubscribe)
	d.server.Register(rpcv1.MethodChatPromptList, d.handleChatPromptList)
	d.server.Register(rpcv1.MethodChatPromptResolve, d.handleChatPromptResolve)
	d.server.Register(rpcv1.MethodChatPromptCancel, d.handleChatPromptCancel)
	d.server.Register(rpcv1.MethodChatPermissionRulesList, d.handleChatPermissionRulesList)
	d.server.Register(rpcv1.MethodChatPermissionRuleRevoke, d.handleChatPermissionRuleRevoke)
	d.server.Register(rpcv1.MethodChatSwarmGet, d.handleChatSwarmGet)
	d.server.Register(rpcv1.MethodChatSwarmWatch, d.handleChatSwarmWatch)
	d.server.Register(rpcv1.MethodChatSwarmUnwatch, d.handleChatSwarmUnwatch)
	d.server.Register(rpcv1.MethodChatSwarmWorkerTranscript, d.handleChatSwarmWorkerTranscript)
}

// PublishChatDelta appends streaming text for a chat item into the session's
// delta coalescer and emits textAppend/toolOutputAppend frames to subscribed clients.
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

func (d *Daemon) handleChatHistoryPage(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.HistoryPageRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.HistoryPage(ctx, params)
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
	release, err := d.beginHandoffSessionOp(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		if err := svc.CloseSession(ctx, sessionID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID}, nil
	})
}

func (d *Daemon) handleChatSessionCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.guardHandoffNewWork(); err != nil {
		return nil, err
	}
	params, err := decodeParams[chat.CreateSessionRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.CreateSession(ctx, params)
	})
}

func (d *Daemon) handleChatSessionFork(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.guardHandoffNewWork(); err != nil {
		return nil, err
	}
	params, err := decodeParams[chat.ForkRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.ForkSession(ctx, params)
	})
}

func (d *Daemon) chatSendHandler(forceSteer bool) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		params, err := decodeParams[chat.SendRequest](raw)
		if err != nil {
			return nil, err
		}
		release, err := d.beginHandoffSessionOp(params.SessionID)
		if err != nil {
			return nil, err
		}
		defer release()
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
	release, err := d.beginHandoffSessionOp(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		if err := svc.StopSession(ctx, sessionID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "paused": string(delivery.PauseStopped)}, nil
	})
}

func (d *Daemon) handleChatSessionHandoff(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.HandoffRequest](raw)
	if err != nil {
		return nil, err
	}
	release, err := d.beginHandoffSessionOp(params.SessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		res, err := svc.HandoffSession(ctx, params)
		if err != nil {
			return nil, err
		}
		if chat.CanonicalProvider(res.TargetAgent) != "antigravity" {
			d.stopSwarmWatcher(res.SessionID)
		}
		return res, nil
	})
}

func (d *Daemon) handleChatSessionClear(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	release, err := d.beginHandoffSessionOp(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		res, err := svc.ClearSession(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		d.stopSwarmWatcher(res.SessionID)
		return res, nil
	})
}

func (d *Daemon) handleChatItemOutput(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.ItemOutputRequest](raw)
	if err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.ReadItemOutput(ctx, params)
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
	release, err := d.beginHandoffSessionOp(params.SessionID)
	if err != nil {
		return nil, err
	}
	defer release()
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
	release, err := d.beginHandoffSessionOp(params.SessionID)
	if err != nil {
		return nil, err
	}
	defer release()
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
	release, err := d.beginHandoffSessionOp(sessionID)
	if err != nil {
		return nil, err
	}
	defer release()
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rev, err := svc.ResumeQueue(ctx, sessionID, explicitEpoch)
		if err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "session_id": sessionID, "queue_revision": rev}, nil
	})
}

func (d *Daemon) trackChatSubForConn(conn *ipc.Conn, subTopic string, unsub func()) {
	if conn == nil || subTopic == "" || unsub == nil {
		return
	}
	d.chatSubMu.Lock()
	if d.connChatSubs == nil {
		d.connChatSubs = make(map[*ipc.Conn]map[string]func())
	}
	subs := d.connChatSubs[conn]
	if subs == nil {
		subs = make(map[string]func())
		d.connChatSubs[conn] = subs
	}
	subs[subTopic] = unsub
	d.chatSubMu.Unlock()
}

func (d *Daemon) untrackChatSubForConn(conn *ipc.Conn, subTopic string) {
	if conn == nil || subTopic == "" {
		return
	}
	d.chatSubMu.Lock()
	if subs := d.connChatSubs[conn]; subs != nil {
		delete(subs, subTopic)
		if len(subs) == 0 {
			delete(d.connChatSubs, conn)
		}
	}
	d.chatSubMu.Unlock()
}

func (d *Daemon) releaseChatSubsForConn(conn *ipc.Conn) {
	if conn == nil {
		return
	}
	d.chatSubMu.Lock()
	subs := d.connChatSubs[conn]
	delete(d.connChatSubs, conn)
	d.chatSubMu.Unlock()
	for _, unsub := range subs {
		if unsub != nil {
			unsub()
		}
	}
}

func (d *Daemon) handleChatSubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ChatSubscribeParams
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.SessionID) == "" {
		return nil, invalidParamsErr(errors.New("session_id is required"))
	}
	sessionID := params.SessionID
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		state, err := svc.GetState(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		conn, ok := ipc.ConnFromContext(ctx)
		if !ok {
			return nil, invalidParamsErr(ipc.ErrNoConnInContext)
		}
		topic := chatTopic(sessionID)
		subTopic := chatSubscriberTopic(sessionID, conn)
		if err := d.server.SubscribeConn(ctx, topic); err != nil {
			if errors.Is(err, ipc.ErrNoConnInContext) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
		if err := d.server.SubscribeConn(ctx, subTopic); err != nil {
			_ = d.server.UnsubscribeConn(ctx, topic)
			if errors.Is(err, ipc.ErrNoConnInContext) {
				return nil, invalidParamsErr(err)
			}
			return nil, err
		}
		var liveSnap *chatjournal.WireEvent
		if params.IncludeLiveSnapshot {
			unsub, snap := svc.SubscribeWireWithSnapshot(sessionID, subTopic, func(event chatjournal.WireEvent) {
				if d.server == nil || d.server.TopicSubscribers(subTopic) == 0 {
					return
				}
				_ = d.server.NotifyTopic(subTopic, rpcv1.MethodChatEvent, chatWireEventNotify{
					SessionID: sessionID,
					Event:     event,
				})
			})
			d.trackChatSubForConn(conn, subTopic, unsub)
			liveSnap = snap
		} else {
			svc.SubscribeWire(sessionID, subTopic, func(event chatjournal.WireEvent) bool {
				if d.server == nil || d.server.TopicSubscribers(subTopic) == 0 {
					return false
				}
				_ = d.server.NotifyTopic(subTopic, rpcv1.MethodChatEvent, chatWireEventNotify{
					SessionID: sessionID,
					Event:     event,
				})
				return true
			})
			d.trackChatSubForConn(conn, subTopic, func() {
				svc.UnsubscribeWire(sessionID, subTopic)
			})
		}
		resp := map[string]any{
			"ok":                 true,
			"session_id":         sessionID,
			"topic":              topic,
			"epoch":              state.Epoch,
			"last_sequence":      state.LastSequence,
			"text_append":        true,
			"tool_output_append": true,
		}
		if liveSnap != nil {
			resp["live_snapshot"] = liveSnap
		}
		return resp, nil
	})
}

func (d *Daemon) handleChatUnsubscribe(ctx context.Context, raw json.RawMessage) (any, error) {
	sessionID, err := decodeSessionID(raw)
	if err != nil {
		return nil, err
	}
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, invalidParamsErr(ipc.ErrNoConnInContext)
	}
	topic := chatTopic(sessionID)
	subTopic := chatSubscriberTopic(sessionID, conn)
	d.untrackChatSubForConn(conn, subTopic)
	if err := d.server.UnsubscribeConn(ctx, topic); err != nil {
		if errors.Is(err, ipc.ErrNoConnInContext) {
			return nil, invalidParamsErr(err)
		}
		return nil, err
	}
	_ = d.server.UnsubscribeConn(ctx, subTopic)
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	if svc != nil {
		svc.UnsubscribeWire(sessionID, subTopic)
	}
	d.detachSwarmWatchForConn(sessionID, conn)
	return map[string]any{"ok": true, "session_id": sessionID, "topic": topic}, nil
}

func (d *Daemon) handleChatPromptList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	d.svcMu.Lock()
	svc := d.chatSvc
	d.svcMu.Unlock()
	if svc == nil {
		return map[string]any{"prompts": []chat.PendingPrompt{}}, nil
	}
	prompts, err := svc.ListPrompts(ctx, params.SessionID)
	if err != nil {
		return nil, mapChatError(err)
	}
	if prompts == nil {
		prompts = []chat.PendingPrompt{}
	}
	return map[string]any{"prompts": prompts}, nil
}

func (d *Daemon) handleChatPromptResolve(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[chat.PromptResolveRequest](raw)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(params.SessionID) != "" {
		release, gerr := d.beginHandoffSessionOp(params.SessionID)
		if gerr != nil {
			return nil, gerr
		}
		defer release()
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		res, rerr := svc.ResolvePrompt(ctx, params)
		if rerr != nil {
			return nil, rerr
		}
		if d.server != nil {
			_, _ = d.server.PublishEvent("approval", "chat.prompt.resolved", res)
		}
		return res, nil
	})
}

func (d *Daemon) handleChatPromptCancel(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		SessionID string `json:"session_id,omitempty"`
		PromptID  string `json:"prompt_id"`
		Reason    string `json:"reason,omitempty"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.PromptID) == "" {
		return nil, invalidParamsErr(errors.New("prompt_id is required"))
	}
	if strings.TrimSpace(params.SessionID) != "" {
		release, gerr := d.beginHandoffSessionOp(params.SessionID)
		if gerr != nil {
			return nil, gerr
		}
		defer release()
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		return svc.CancelPrompt(ctx, params.SessionID, params.PromptID, params.Reason)
	})
}

func (d *Daemon) handleChatPermissionRulesList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		ProjectKey string `json:"project_key,omitempty"`
	}
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		rules, err := svc.ListPermissionRules(ctx, params.ProjectKey)
		if err != nil {
			return nil, err
		}
		if rules == nil {
			rules = []chat.PermissionRule{}
		}
		return map[string]any{"rules": rules}, nil
	})
}

func (d *Daemon) handleChatPermissionRuleRevoke(ctx context.Context, raw json.RawMessage) (any, error) {
	if err := d.guardHandoffNewWork(); err != nil {
		return nil, err
	}
	var params struct {
		RuleID string `json:"rule_id"`
	}
	if err := json.Unmarshal(raw, &params); err != nil || strings.TrimSpace(params.RuleID) == "" {
		return nil, invalidParamsErr(errors.New("rule_id is required"))
	}
	return d.withChatService(ctx, func(svc *chat.Service) (any, error) {
		if err := svc.RevokePermissionRule(ctx, params.RuleID); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "rule_id": params.RuleID}, nil
	})
}

func (d *Daemon) resolveSessionMCPServers(
	ctx context.Context,
	db *sql.DB,
	sess chatjournal.Session,
	provider string,
) []adapters.MCPServerSpec {
	if strings.TrimSpace(sess.ID) == "" {
		return nil
	}
	isBot := strings.HasPrefix(sess.ID, "bot-")
	var botID, botName string
	if db != nil {
		if bot, ok := lookupBotForSession(ctx, db, sess.ID); ok {
			isBot = true
			botID = bot.id
			botName = bot.name
		}
	}
	var specs []adapters.MCPServerSpec
	if d.mcpSrv != nil {
		var identity mcpserver.CallerIdentity
		includeADE := false
		if isBot {
			if !d.botsSuspended.Load() {
				includeADE = true
				identity = mcpserver.CallerIdentity{
					Preset:      controlspec.PresetBot,
					Initiator:   "bot",
					SessionID:   sess.ID,
					BotID:       botID,
					WorkspaceID: strings.TrimSpace(sess.WorkspaceID),
					ProjectID:   lookupSessionProjectID(ctx, db, sess),
				}
			}
		} else if pluginEnabled, _ := d.mcpSrv.Policy(); pluginEnabled {
			includeADE = true
			identity = mcpserver.CallerIdentity{
				Preset:      controlspec.PresetChatAgent,
				Initiator:   "chat",
				SessionID:   sess.ID,
				WorkspaceID: strings.TrimSpace(sess.WorkspaceID),
				ProjectID:   lookupSessionProjectID(ctx, db, sess),
			}
		}
		if includeADE {
			if spec, ok := d.resolveExternalEdgeMCPSpec(ctx, identity); ok {
				specs = append(specs, spec)
			} else if origin, err := d.ensureADERelayOrigin(ctx); err == nil && origin != "" {
				d.mcpSrv.RevokeSession(sess.ID)
				if rawTok, _, err := d.mcpSrv.MintToken(identity); err == nil {
					specs = append(specs, adapters.MCPServerSpec{
						Name: mcpserver.DefaultServerName,
						URL:  strings.TrimRight(origin, "/") + "/ade/mcp",
						Headers: map[string]string{
							"Authorization": "Bearer " + rawTok,
						},
					})
				}
			}
		}
	}
	if isBot && botID != "" && !d.botsSuspended.Load() {
		if botSvc, err := d.ensureBotsService(ctx); err == nil && botSvc != nil {
			specs = append(specs, botSvc.ResolveBotMCPServers(ctx, botID, provider)...)
		}
		specs = append(specs, d.resolveEnabledBotPluginMCPServers(ctx, botID, botName, sess.ID, provider)...)
	}
	if len(specs) > 0 && isAntigravityProvider(provider) {
		specs = relay.BuildACPMCPServers(provider, specs, botID)
	}
	return specs
}

func (d *Daemon) resolveExternalEdgeMCPSpec(
	ctx context.Context,
	identity mcpserver.CallerIdentity,
) (adapters.MCPServerSpec, bool) {
	cfg := d.ensureExternalEdgeConfig(ctx)
	if !cfg.Enabled {
		return adapters.MCPServerSpec{}, false
	}
	if cfg.HasEndpoint {
		cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		var mintRes struct {
			Token   string `json:"token"`
			TokenID string `json:"token_id"`
			MCPURL  string `json:"mcp_url"`
			URL     string `json:"url"`
			Origin  string `json:"origin"`
		}
		err := d.callExternalIPC(cctx, cfg.Endpoint, "edge.mcp.mint_token", map[string]any{
			"preset":       string(identity.Preset),
			"initiator":    identity.Initiator,
			"session_id":   identity.SessionID,
			"bot_id":       identity.BotID,
			"worker_id":    identity.WorkerID,
			"project_id":   identity.ProjectID,
			"workspace_id": identity.WorkspaceID,
			"tab_id":       identity.TabID,
			"pane_id":      identity.PaneID,
		}, &mintRes)
		if err == nil && strings.TrimSpace(mintRes.Token) != "" {
			rawURL := firstNonEmptyStr(mintRes.MCPURL, mintRes.URL, cfg.MCPURL)
			if rawURL == "" && strings.TrimSpace(mintRes.Origin) != "" {
				rawURL = strings.TrimRight(strings.TrimSpace(mintRes.Origin), "/") + "/ade/mcp"
			}
			if rawURL == "" {
				var infoRes struct {
					Enabled bool   `json:"enabled"`
					MCPURL  string `json:"mcp_url"`
					URL     string `json:"url"`
					Origin  string `json:"origin"`
				}
				if ierr := d.callExternalIPC(cctx, cfg.Endpoint, "edge.mcp.info", nil, &infoRes); ierr == nil {
					rawURL = firstNonEmptyStr(infoRes.MCPURL, infoRes.URL)
					if rawURL == "" && strings.TrimSpace(infoRes.Origin) != "" {
						rawURL = strings.TrimRight(strings.TrimSpace(infoRes.Origin), "/") + "/ade/mcp"
					}
				}
			}
			if normURL, nerr := normalizeLoopbackMCPURL(rawURL); nerr == nil && normURL != "" {
				return adapters.MCPServerSpec{
					Name: mcpserver.DefaultServerName,
					URL:  normURL,
					Headers: map[string]string{
						"Authorization": "Bearer " + strings.TrimSpace(mintRes.Token),
					},
				}, true
			}
		}
	}
	if cfg.MCPURL != "" {
		normURL, err := normalizeLoopbackMCPURL(cfg.MCPURL)
		if err != nil || normURL == "" {
			return adapters.MCPServerSpec{}, false
		}
		tok := strings.TrimSpace(cfg.MCPToken)
		if tok == "" && d.mcpSrv != nil {
			d.mcpSrv.RevokeSession(identity.SessionID)
			if minted, _, merr := d.mcpSrv.MintToken(identity); merr == nil {
				tok = minted
			}
		}
		if tok == "" {
			return adapters.MCPServerSpec{}, false
		}
		return adapters.MCPServerSpec{
			Name: mcpserver.DefaultServerName,
			URL:  normURL,
			Headers: map[string]string{
				"Authorization": "Bearer " + tok,
			},
		}, true
	}
	return adapters.MCPServerSpec{}, false
}

func lookupSessionProjectID(ctx context.Context, db *sql.DB, sess chatjournal.Session) string {
	wsID := strings.TrimSpace(sess.WorkspaceID)
	if db == nil || wsID == "" {
		return ""
	}
	var projectID string
	if err := db.QueryRowContext(
		ctx, `SELECT project_id FROM workspaces WHERE id = ? LIMIT 1`, wsID,
	).Scan(&projectID); err != nil {
		return ""
	}
	return strings.TrimSpace(projectID)
}

func mapChatError(err error) error {
	switch {
	case errors.Is(err, chat.ErrSourceNotFound),
		errors.Is(err, chat.ErrPromptNotFound),
		errors.Is(err, chat.ErrPermissionRuleNotFound),
		errors.Is(err, chatjournal.ErrNotFound),
		errors.Is(err, delivery.ErrNotFound),
		errors.Is(err, handoff.ErrNotFound),
		errors.Is(err, checkpoints.ErrInvalidTarget),
		errors.Is(err, attachments.ErrUploadNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, chat.ErrInvalidArgument),
		errors.Is(err, chat.ErrInvalidPrompt),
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
		errors.Is(err, chat.ErrPromptSettled),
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
	envID                string
	workingDir           string
	runtimeEnv           string
	allowWorkerApprovals bool
	templateID           string
	cliHomeOverrides     map[string]string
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
				EnvID:                bot.envID,
				WorkingDir:           bot.workingDir,
				RuntimeEnv:           bot.runtimeEnv,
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
	wslDistro, isWSL := bots.ParseWSLDistro(bot.envID)
	cwd := bots.EffectiveBotWorkingDir(bot.envID, bot.workingDir, bot.id, folder)
	isDefaultWSLDir := isWSL && strings.TrimSpace(bot.workingDir) == "" && cwd != ""
	if isDefaultWSLDir {
		bots.EnsureWSLBotWorkingDir(bot.envID, cwd, bots.RuntimeEnvDiscoveryOptions{})
	}
	cliForBot := botCLI
	if isWSL {
		if wslCLI, ok := bots.ConvertWindowsPathToWSL(wslDistro, botCLI); ok {
			cliForBot = wslCLI
		}
	}
	isolatedWorkspace := isWSL ||
		(strings.TrimSpace(bot.workingDir) != "" &&
			(folder == "" || !strings.EqualFold(filepath.Clean(cwd), filepath.Clean(folder))))
	sessionDir, sessionTmp := bots.EnsureSessionScratchDir(
		bot.envID, cwd, sessID, bots.RuntimeEnvDiscoveryOptions{},
	)
	dataDir, _ := d.surfaceDataDir()
	sysSkillsDir := ""
	if dataDir != "" {
		sysSkillsDir, _ = bothome.InstallSystemSkills(dataDir)
	}
	pluginSkillDirs := d.resolveEnabledBotPluginSkillDirs(ctx)
	syncBotLaunchSkills(folder, agent, sysSkillsDir, bot.envID, bot.id, isDefaultWSLDir, pluginSkillDirs)
	skillDirs, openUISkillDir := resolveBotSkillDirs(dataDir, folder, wslDistro, isWSL, pluginSkillDirs)
	instructions := bothome.BuildPreamble(bothome.PreambleInput{
		BotID:             bot.id,
		Name:              bot.name,
		Agent:             agent,
		BotCLI:            cliForBot,
		WorkingDir:        cwd,
		SessionID:         sessID,
		SessionDir:        sessionDir,
		SystemSkillRoot:   openUISkillDir,
		IsolatedWorkspace: isolatedWorkspace,
		Soul:              soulText,
		Memory:            memText,
	})
	env := map[string]string{
		"NEOWARP_BOT_CLI":    cliForBot,
		"NEOWARP_BOT_ID":     bot.id,
		"NEOWARP_SESSION_ID": sessID,
	}
	if openUISkillDir != "" {
		env["NEOWARP_OPENUI_SKILL_DIR"] = openUISkillDir
	}
	if sessionDir != "" {
		env["NEOWARP_SESSION_DIR"] = sessionDir
	}
	if sessionTmp != "" {
		env["TMPDIR"] = sessionTmp
		if !isWSL {
			env["TEMP"] = sessionTmp
			env["TMP"] = sessionTmp
		}
	}
	if rtEnv, pathPrepend := bots.ResolveRuntimeEnvOverlay(
		bot.envID, cwd, bot.runtimeEnv, bots.RuntimeEnvDiscoveryOptions{},
	); len(rtEnv) > 0 || len(pathPrepend) > 0 {
		for k, v := range rtEnv {
			env[k] = v
		}
		if len(pathPrepend) > 0 {
			sep := ":"
			if !isWSL && runtime.GOOS == "windows" {
				sep = ";"
			}
			env[procspawn.EnvPathPrepend] = strings.Join(pathPrepend, sep)
		}
	}
	accountHome := resolveBotCLIHomeOverride(bot.cliHomeOverrides, agent)
	if strings.EqualFold(strings.TrimSpace(agent), "agui") {
		ep, hdr, tok := d.resolveBotAGUICredentials(ctx, bot)
		if ep != "" {
			accountHome = ep
		}
		if hdr != "" {
			env["AGUI_AUTH_HEADER"] = hdr
		}
		if tok != "" {
			env["AGUI_AUTH_TOKEN"] = tok
		}
	}
	return chat.SessionLaunchOverrides{
		WSLDistro:    wslDistro,
		CWD:          cwd,
		EnsureCWD:    isDefaultWSLDir,
		AccountHome:  accountHome,
		Instructions: instructions,
		Env:          env,
		SkillDirs:    skillDirs,
	}
}

func resolveBotSkillDirs(dataDir, botFolder, wslDistro string, isWSL bool, extraSkillDirs ...[]string) ([]string, string) {
	seen := make(map[string]struct{})
	var rawDirs []string
	addDir := func(dir string) {
		clean := strings.TrimSpace(dir)
		if clean == "" {
			return
		}
		name := filepath.Base(clean)
		if _, dup := seen[name]; dup {
			return
		}
		seen[name] = struct{}{}
		rawDirs = append(rawDirs, clean)
	}
	if botFolder != "" {
		if own, err := bothome.BotOwnSkillFolders(botFolder); err == nil {
			for _, dir := range own {
				addDir(dir)
			}
		}
	}
	var sysDirs []string
	if dataDir != "" {
		sysDirs, _ = bothome.SystemSkillFolders(dataDir)
	}
	if len(sysDirs) == 0 && botFolder != "" {
		sysDirs, _ = bothome.SystemSkillFolders(botFolder)
	}
	for _, dir := range sysDirs {
		addDir(dir)
	}
	for _, group := range extraSkillDirs {
		for _, dir := range group {
			addDir(dir)
		}
	}
	out := make([]string, 0, len(rawDirs))
	openUISkillDir := ""
	for _, dir := range rawDirs {
		resolved := dir
		if isWSL {
			if wslPath, ok := bots.ConvertWindowsPathToWSL(wslDistro, dir); ok {
				resolved = wslPath
			}
		}
		out = append(out, resolved)
		if filepath.Base(dir) == bothome.OpenUISkillName && openUISkillDir == "" {
			openUISkillDir = resolved
		}
	}
	return out, openUISkillDir
}

func syncBotLaunchSkills(
	folder, agent, sysSkillsDir, envID, botID string,
	isDefaultWSLDir bool,
	pluginSkillDirs []string,
) {
	var merged []string
	if folder != "" {
		if res, err := bothome.SyncOwnSkills(folder, bothome.SkillSyncOptions{
			Agent:           agent,
			SystemSkillsDir: sysSkillsDir,
			ExtraSkillDirs:  pluginSkillDirs,
		}); err == nil {
			merged = res.PiSkillDirs
		}
	}
	if !isDefaultWSLDir {
		return
	}
	hostDir := bots.DefaultWSLBotWorkingHostDir(envID, botID, bots.RuntimeEnvDiscoveryOptions{})
	if hostDir == "" {
		return
	}
	if len(merged) == 0 {
		merged = pluginSkillDirs
	}
	_, _ = bothome.SyncTargetSkills(hostDir, merged)
}

func (d *Daemon) resolveBotAGUICredentials(ctx context.Context, bot botLaunchRow) (endpoint, authHeader, authToken string) {
	b := bots.Bot{
		ID:               bot.id,
		Folder:           bot.folder,
		CLIHomeOverrides: bot.cliHomeOverrides,
	}
	if svc, err := d.ensureBotsService(ctx); err == nil && svc != nil {
		return svc.ResolveAGUICredentials(b)
	}
	return strings.TrimSpace(bot.cliHomeOverrides["agui"]),
		strings.TrimSpace(bot.cliHomeOverrides["agui_auth_header"]),
		""
}

func (d *Daemon) resolveBotModelProbe(ctx context.Context, db *sql.DB, req chat.ListModelsRequest) chat.ModelProbeOverrides {
	if db == nil {
		return chat.ModelProbeOverrides{}
	}
	var bot botLaunchRow
	var ok bool
	if bid := strings.TrimSpace(req.BotID); bid != "" {
		bot, ok = loadBotLaunchRow(ctx, db, bid)
	}
	if !ok && strings.TrimSpace(req.SessionID) != "" {
		bot, ok = lookupBotForSession(ctx, db, strings.TrimSpace(req.SessionID))
	}
	if !ok {
		return chat.ModelProbeOverrides{}
	}
	wslDistro, _ := bots.ParseWSLDistro(bot.envID)
	out := chat.ModelProbeOverrides{WSLDistro: wslDistro}
	if strings.EqualFold(strings.TrimSpace(req.AgentKind), "agui") {
		out.Endpoint, out.AuthHeader, out.AuthToken = d.resolveBotAGUICredentials(ctx, bot)
	}
	return out
}

func resolveBotCLIHomeOverride(overrides map[string]string, agent string) string {
	if len(overrides) == 0 {
		return ""
	}
	var keys []string
	switch strings.ToLower(strings.TrimSpace(agent)) {
	case "codex":
		keys = []string{"codex", "CODEX_HOME"}
	case "pi":
		keys = []string{"pi", "PI_CODING_AGENT_DIR"}
	case "claude", "claude-code":
		keys = []string{"claude", "CLAUDE_CONFIG_DIR"}
	case "agy", "antigravity":
		keys = []string{"agy", "antigravity", "GEMINI_DIR", "GEMINI_CLI_HOME"}
	default:
		keys = []string{strings.ToLower(strings.TrimSpace(agent))}
	}
	for _, k := range keys {
		if v := strings.TrimSpace(overrides[k]); v != "" {
			return v
		}
	}
	return ""
}

func parseCLIHomeOverrides(raw string) map[string]string {
	clean := strings.TrimSpace(raw)
	if clean == "" || clean == "{}" {
		return nil
	}
	var m map[string]string
	if json.Unmarshal([]byte(clean), &m) != nil || len(m) == 0 {
		return nil
	}
	return m
}

func lookupBotForSession(ctx context.Context, db *sql.DB, sessionID string) (botLaunchRow, bool) {
	var linkedBotID string
	_ = db.QueryRowContext(
		ctx,
		`SELECT bot_id FROM bot_sessions WHERE chat_session_id = ? LIMIT 1`,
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
		`SELECT id, slug, name, agent, folder, env_id, working_dir, runtime_env,
		        allow_worker_approvals, template_id, cli_home_overrides_json FROM bots`,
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
		var overridesJSON string
		if err := rows.Scan(
			&r.id, &r.slug, &r.name, &r.agent, &r.folder, &r.envID, &r.workingDir, &r.runtimeEnv,
			&allowInt, &r.templateID, &overridesJSON,
		); err != nil {
			continue
		}
		r.allowWorkerApprovals = allowInt != 0
		r.cliHomeOverrides = parseCLIHomeOverrides(overridesJSON)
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
	var overridesJSON string
	err := db.QueryRowContext(
		ctx,
		`SELECT id, slug, name, agent, folder, env_id, working_dir, runtime_env,
		        allow_worker_approvals, template_id, cli_home_overrides_json
		 FROM bots WHERE id = ? OR slug = ? LIMIT 1`,
		botID, botID,
	).Scan(
		&r.id, &r.slug, &r.name, &r.agent, &r.folder, &r.envID, &r.workingDir, &r.runtimeEnv,
		&allowInt, &r.templateID, &overridesJSON,
	)
	if err != nil {
		return botLaunchRow{}, false
	}
	r.allowWorkerApprovals = allowInt != 0
	r.cliHomeOverrides = parseCLIHomeOverrides(overridesJSON)
	return r, true
}
