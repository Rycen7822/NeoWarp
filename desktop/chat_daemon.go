package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/journal"
	coreprojects "github.com/Rycen7822/NeoWarp/core/projects"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/projects"
	"github.com/Rycen7822/NeoWarp/platform/i18n"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

const maxPendingChatUIUpdates = 512

type pendingChatUIStore struct {
	mu     sync.Mutex
	bySess map[*chatui.SessionState][]func()
	closed map[weak.Pointer[chatui.SessionState]]struct{}
}

var pendingChatUI pendingChatUIStore

func (p *pendingChatUIStore) isClosed(sess *chatui.SessionState) bool {
	if sess == nil {
		return false
	}
	wp := weak.Make(sess)
	p.mu.Lock()
	_, closed := p.closed[wp]
	p.mu.Unlock()
	return closed
}

func (p *pendingChatUIStore) close(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	wp := weak.Make(sess)
	p.mu.Lock()
	delete(p.bySess, sess)
	if p.closed == nil {
		p.closed = make(map[weak.Pointer[chatui.SessionState]]struct{})
	}
	if _, exists := p.closed[wp]; !exists {
		p.closed[wp] = struct{}{}
		runtime.AddCleanup(sess, func(key weak.Pointer[chatui.SessionState]) {
			p.mu.Lock()
			delete(p.closed, key)
			p.mu.Unlock()
		}, wp)
	}
	p.mu.Unlock()
}

func (p *pendingChatUIStore) enqueue(sess *chatui.SessionState, fn func()) {
	if sess == nil || fn == nil {
		return
	}
	wp := weak.Make(sess)
	p.mu.Lock()
	if _, closed := p.closed[wp]; closed {
		p.mu.Unlock()
		return
	}
	if p.bySess == nil {
		p.bySess = make(map[*chatui.SessionState][]func())
	}
	q := p.bySess[sess]
	if len(q) >= maxPendingChatUIUpdates {
		q = append(q[1:], fn)
	} else {
		q = append(q, fn)
	}
	p.bySess[sess] = q
	p.mu.Unlock()
}

func (p *pendingChatUIStore) drain(sess *chatui.SessionState) []func() {
	if sess == nil {
		return nil
	}
	p.mu.Lock()
	q := p.bySess[sess]
	delete(p.bySess, sess)
	p.mu.Unlock()
	return q
}

func (p *pendingChatUIStore) drop(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	p.mu.Lock()
	delete(p.bySess, sess)
	p.mu.Unlock()
}

type chatOptGens struct {
	agent    uint64
	perm     uint64
	model    uint64
	effort   uint64
	fast     uint64
	planMode uint64
	goal     uint64
}

type chatLiveFieldGens struct {
	busy       uint64
	usage      uint64
	plan       uint64
	queuePause uint64
	prompt     uint64
}

type chatSessionSyncMeta struct {
	liveGen        uint64
	liveFields     chatLiveFieldGens
	queueSeq       uint64
	opts           chatOptGens
	hasOlderCached bool
	hasOlder       bool
	olderCursor    string
}

type chatQueueRollback struct {
	queue    []chatui.QueuedMessage
	hasQueue bool
	pause    chatui.QueuePauseState
	hasPause bool
}

var (
	chatForkMu   sync.Mutex
	chatForkWait = make(map[string]chan struct{})
)

func (h *ADEHost) getChatSyncMetaLocked(sess *chatui.SessionState) *chatSessionSyncMeta {
	if h.chatSync == nil {
		h.chatSync = make(map[*chatui.SessionState]*chatSessionSyncMeta)
	}
	if m := h.chatSync[sess]; m != nil {
		return m
	}
	m := &chatSessionSyncMeta{}
	h.chatSync[sess] = m
	return m
}

func (h *ADEHost) bumpChatLiveEventGen(sess *chatui.SessionState) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	h.getChatSyncMetaLocked(sess).liveGen++
	h.chatSyncMu.Unlock()
}

func (h *ADEHost) chatLiveEventGen(sess *chatui.SessionState) uint64 {
	if h == nil || sess == nil {
		return 0
	}
	h.chatSyncMu.Lock()
	var gen uint64
	if m := h.chatSync[sess]; m != nil {
		gen = m.liveGen
	}
	h.chatSyncMu.Unlock()
	return gen
}

func (h *ADEHost) bumpChatLocalOptGen(sess *chatui.SessionState, fields ...string) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	m := h.getChatSyncMetaLocked(sess)
	for _, f := range fields {
		switch f {
		case "agent":
			m.opts.agent++
		case "perm":
			m.opts.perm++
		case "model":
			m.opts.model++
		case "effort":
			m.opts.effort++
		case "fast":
			m.opts.fast++
		case "plan_mode":
			m.opts.planMode++
		case "goal":
			m.opts.goal++
		}
	}
	h.chatSyncMu.Unlock()
}

func (h *ADEHost) bumpChatLiveBusy(sess *chatui.SessionState) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	h.getChatSyncMetaLocked(sess).liveFields.busy++
	h.chatSyncMu.Unlock()
}

func (h *ADEHost) recordChatLiveWireFields(sess *chatui.SessionState, p preparedWireEvent) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	m := h.getChatSyncMetaLocked(sess)
	m.liveFields.busy++
	if p.usage != nil {
		m.liveFields.usage++
	}
	if p.hasPlan {
		m.liveFields.plan++
	}
	if p.pauseReason != "" || p.lifecycleChanged {
		m.liveFields.queuePause++
	}
	if p.promptEvent {
		m.liveFields.prompt++
	}
	h.chatSyncMu.Unlock()
}

func (h *ADEHost) snapshotChatSyncMeta(sess *chatui.SessionState) (uint64, chatOptGens) {
	liveGen, _, opts := h.snapshotChatSyncMetaWithFields(sess)
	return liveGen, opts
}

func (h *ADEHost) snapshotChatSyncMetaWithFields(sess *chatui.SessionState) (uint64, chatLiveFieldGens, chatOptGens) {
	if h == nil || sess == nil {
		return 0, chatLiveFieldGens{}, chatOptGens{}
	}
	h.chatSyncMu.Lock()
	m := h.getChatSyncMetaLocked(sess)
	liveGen, fields, opts := m.liveGen, m.liveFields, m.opts
	h.chatSyncMu.Unlock()
	return liveGen, fields, opts
}

func (h *ADEHost) cacheChatHistoryCursor(sess *chatui.SessionState, hasOlder bool, cursor string) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	m := h.getChatSyncMetaLocked(sess)
	m.hasOlderCached = true
	m.hasOlder = hasOlder
	m.olderCursor = strings.TrimSpace(cursor)
	h.chatSyncMu.Unlock()
}

func (h *ADEHost) getChatHistoryCursorCache(sess *chatui.SessionState) (bool, string, bool) {
	if h == nil || sess == nil {
		return false, "", false
	}
	h.chatSyncMu.Lock()
	m := h.chatSync[sess]
	if m == nil || !m.hasOlderCached {
		h.chatSyncMu.Unlock()
		return false, "", false
	}
	hasOlder, cursor := m.hasOlder, m.olderCursor
	h.chatSyncMu.Unlock()
	return hasOlder, cursor, true
}

func (h *ADEHost) deleteChatSyncMeta(sess *chatui.SessionState) {
	if h == nil || sess == nil {
		return
	}
	h.chatSyncMu.Lock()
	delete(h.chatSync, sess)
	h.chatSyncMu.Unlock()
	deleteChatDrainState(sess)
	clearChatSubscribeForSession(sess.SessionID)
}

func (h *ADEHost) clearChatSyncMetaFor(sessions map[string]*chatui.SessionState) {
	if h == nil {
		return
	}
	h.chatSyncMu.Lock()
	oldSync := h.chatSync
	h.chatSync = nil
	h.chatSyncMu.Unlock()
	for sess := range oldSync {
		if sess != nil {
			deleteChatDrainState(sess)
			clearChatSubscribeForSession(sess.SessionID)
		}
	}
	for id, sess := range sessions {
		if sess != nil {
			deleteChatDrainState(sess)
			clearChatSubscribeForSession(sess.SessionID)
		}
		if id != "" {
			clearChatSubscribeForSession(id)
		}
	}
}

func (sh *Shell) chatSyncADE() *ADEHost {
	if sh == nil || sh.wb == nil {
		return nil
	}
	return sh.wb.ade
}

func (h *ADEHost) bumpChatQueueSeq(sess *chatui.SessionState) uint64 {
	if h == nil || sess == nil {
		return 0
	}
	h.chatSyncMu.Lock()
	m := h.getChatSyncMetaLocked(sess)
	m.queueSeq++
	seq := m.queueSeq
	h.chatSyncMu.Unlock()
	return seq
}

func (h *ADEHost) chatQueueSeq(sess *chatui.SessionState) uint64 {
	if h == nil || sess == nil {
		return 0
	}
	h.chatSyncMu.Lock()
	var seq uint64
	if m := h.chatSync[sess]; m != nil {
		seq = m.queueSeq
	}
	h.chatSyncMu.Unlock()
	return seq
}

func (sh *Shell) bumpChatQueueSeq(sess *chatui.SessionState) uint64 {
	if ade := sh.chatSyncADE(); ade != nil {
		return ade.bumpChatQueueSeq(sess)
	}
	return 0
}

func (sh *Shell) chatQueueSeq(sess *chatui.SessionState) uint64 {
	if ade := sh.chatSyncADE(); ade != nil {
		return ade.chatQueueSeq(sess)
	}
	return 0
}

func (sh *Shell) bumpChatLocalOptGen(sess *chatui.SessionState, fields ...string) {
	if ade := sh.chatSyncADE(); ade != nil {
		ade.bumpChatLocalOptGen(sess, fields...)
	}
}

func (sh *Shell) snapshotChatSyncMeta(sess *chatui.SessionState) (uint64, chatOptGens) {
	if ade := sh.chatSyncADE(); ade != nil {
		return ade.snapshotChatSyncMeta(sess)
	}
	return 0, chatOptGens{}
}

func (sh *Shell) snapshotChatSyncMetaWithFields(sess *chatui.SessionState) (uint64, chatLiveFieldGens, chatOptGens) {
	if ade := sh.chatSyncADE(); ade != nil {
		return ade.snapshotChatSyncMetaWithFields(sess)
	}
	return 0, chatLiveFieldGens{}, chatOptGens{}
}

func (sh *Shell) cacheChatHistoryCursor(sess *chatui.SessionState, hasOlder bool, cursor string) {
	if ade := sh.chatSyncADE(); ade != nil {
		ade.cacheChatHistoryCursor(sess, hasOlder, cursor)
	}
}

func (sh *Shell) getChatHistoryCursorCache(sess *chatui.SessionState) (bool, string, bool) {
	if ade := sh.chatSyncADE(); ade != nil {
		return ade.getChatHistoryCursorCache(sess)
	}
	return false, "", false
}

func beginChatForkSync(sessionID string) func() {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return func() {}
	}
	ch := make(chan struct{})
	chatForkMu.Lock()
	chatForkWait[clean] = ch
	chatForkMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			chatForkMu.Lock()
			if chatForkWait[clean] == ch {
				delete(chatForkWait, clean)
			}
			chatForkMu.Unlock()
			close(ch)
		})
	}
}

func waitChatForkSync(ctx context.Context, sessionID string) {
	clean := strings.TrimSpace(sessionID)
	if clean == "" {
		return
	}
	chatForkMu.Lock()
	ch := chatForkWait[clean]
	chatForkMu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-ctx.Done():
	}
}

func (sh *Shell) flushPendingChatUI(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sh.closed.Load() {
		pendingChatUI.drop(sess)
		return
	}
	for _, fn := range pendingChatUI.drain(sess) {
		if sh.closed.Load() {
			return
		}
		fn()
	}
}

func (sh *Shell) flushAllPendingChatUI() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		sh.flushPendingChatUI(sess)
	})
}

func (sh *Shell) scheduleFlushPendingChatUI(sess *chatui.SessionState) {
	if sess == nil || sh.closed.Load() {
		return
	}
	if c := ui.Current(); c != nil {
		c.Post(func() { sh.flushPendingChatUI(sess) })
	}
}

func (sh *Shell) postChatUI(sess *chatui.SessionState, update func()) bool {
	if update == nil || sh.closed.Load() {
		return false
	}
	if sess != nil && pendingChatUI.isClosed(sess) {
		return false
	}
	wrapped := func() {
		if !sh.closed.Load() && (sess == nil || !pendingChatUI.isClosed(sess)) {
			update()
		}
	}
	if sess != nil && sess.Post(wrapped) {
		return true
	}
	if sh.uiCtx.Post(wrapped) {
		return true
	}
	if sess == nil {
		return false
	}
	pendingChatUI.enqueue(sess, wrapped)
	flush := func() { sh.flushPendingChatUI(sess) }
	if sess.Post(flush) {
		return true
	}
	sh.uiCtx.Post(flush)
	return true
}

func (sh *Shell) effectiveChatWorkspaceDir() string {
	if root := sh.activeWorkspaceRoot(); root != "" {
		return root
	}
	if d := resolveDataDir(sh.cfg.DataDir); d != "" {
		return d
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
		return cwd
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "."
}

type wireSessionSnapshot struct {
	Session struct {
		ID           string `json:"id"`
		ProviderKind string `json:"provider_kind"`
		WorkspaceDir string `json:"workspace_dir"`
		Title        string `json:"title"`
	} `json:"session"`
	State struct {
		PermissionMode   string `json:"permission_mode"`
		InteractionMode  string `json:"interaction_mode"`
		ActiveTurnItemID string `json:"active_turn_item_id"`
		ContextUsageJSON string `json:"context_usage_json"`
		QueuePauseJSON   string `json:"queue_pause_json"`
		ThreadGoalJSON   string `json:"thread_goal_json"`
	} `json:"state"`
	Busy                bool            `json:"busy"`
	Compacting          bool            `json:"compacting,omitempty"`
	CompactingStartedAt string          `json:"compacting_started_at,omitempty"`
	ActiveTurnItemID    string          `json:"active_turn_item_id"`
	PermissionMode      string          `json:"permission_mode"`
	Model               string          `json:"model"`
	ModelLabel          string          `json:"model_label"`
	Effort              string          `json:"effort"`
	Fast                bool            `json:"fast"`
	PlanMode            bool            `json:"plan_mode"`
	ContextUsage        json.RawMessage `json:"context_usage"`
	PlanSteps           json.RawMessage `json:"plan_steps"`
	ThreadGoal          *wireThreadGoal `json:"thread_goal"`
	QueuePause          *wireQueuePause `json:"queue_pause"`
}

type wireThreadGoal struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

type wireQueuePauseEntry struct {
	Reason     string `json:"reason"`
	Detail     string `json:"detail"`
	UsageLimit bool   `json:"usage_limit"`
}

type wireQueuePause struct {
	Pauses     []wireQueuePauseEntry `json:"pauses"`
	Entries    []wireQueuePauseEntry `json:"entries"`
	Paused     bool                  `json:"paused"`
	Reason     string                `json:"reason"`
	UsageLimit bool                  `json:"usage_limit"`
	Detail     string                `json:"detail"`
}

func parseQueuePauseSnapshot(qp *wireQueuePause, rawJSON string) (chatui.QueuePauseState, bool) {
	src := qp
	trimmedRaw := strings.TrimSpace(rawJSON)
	if src == nil && trimmedRaw == "" {
		return chatui.QueuePauseState{}, true
	}
	if src == nil {
		var parsed wireQueuePause
		if json.Unmarshal([]byte(trimmedRaw), &parsed) == nil {
			src = &parsed
		}
	}
	if src == nil {
		return chatui.QueuePauseState{}, false
	}
	entries := src.Pauses
	if len(entries) == 0 {
		entries = src.Entries
	}
	if len(entries) > 0 {
		last := entries[len(entries)-1]
		reason := strings.TrimSpace(last.Reason)
		usageLimit := last.UsageLimit ||
			strings.EqualFold(reason, "usage_limit") ||
			strings.EqualFold(reason, "usage-limit")
		for _, e := range entries {
			if e.UsageLimit ||
				strings.EqualFold(strings.TrimSpace(e.Reason), "usage_limit") ||
				strings.EqualFold(strings.TrimSpace(e.Reason), "usage-limit") {
				usageLimit = true
				break
			}
		}
		return chatui.QueuePauseState{
			Paused:     true,
			Reason:     reason,
			UsageLimit: usageLimit,
			Detail:     strings.TrimSpace(last.Detail),
		}, true
	}
	if src.Paused || strings.TrimSpace(src.Reason) != "" {
		reason := strings.TrimSpace(src.Reason)
		return chatui.QueuePauseState{
			Paused:     src.Paused || reason != "",
			Reason:     reason,
			UsageLimit: src.UsageLimit || strings.EqualFold(reason, "usage_limit") || strings.EqualFold(reason, "usage-limit"),
			Detail:     strings.TrimSpace(src.Detail),
		}, true
	}
	return chatui.QueuePauseState{}, true
}

func parsePermissionModeValue(raw string) (chatui.PermissionMode, bool) {
	switch chatui.PermissionMode(strings.ToLower(strings.TrimSpace(raw))) {
	case chatui.PermissionAsk:
		return chatui.PermissionAsk, true
	case chatui.PermissionAcceptEdits:
		return chatui.PermissionAcceptEdits, true
	case chatui.PermissionAuto:
		return chatui.PermissionAuto, true
	case chatui.PermissionFullAccess:
		return chatui.PermissionFullAccess, true
	case chatui.PermissionOwn:
		return chatui.PermissionOwn, true
	default:
		return "", false
	}
}

type chatSubscribeResponse struct {
	LiveSnapshot *journal.WireEvent `json:"live_snapshot,omitempty"`
}

type chatSubscribeKey struct {
	client    *ipc.Client
	sessionID string
}

type chatSubscribeFlight struct {
	done chan struct{}
	res  chatSubscribeResponse
	err  error
}

var (
	chatSubMu       sync.Mutex
	chatSubscribed  = make(map[chatSubscribeKey]struct{})
	chatSubInFlight = make(map[chatSubscribeKey]*chatSubscribeFlight)
)

func clearChatSubscribeForSession(sessID string) {
	clean := strings.TrimSpace(sessID)
	if clean == "" {
		return
	}
	chatSubMu.Lock()
	for k := range chatSubscribed {
		if k.sessionID == clean || k.client == nil || k.client.Closed() {
			delete(chatSubscribed, k)
		}
	}
	chatSubMu.Unlock()
}

func callChatSubscribeRPC(
	ctx context.Context,
	client *ipc.Client,
	sessID string,
	includeLiveSnapshot bool,
	force bool,
) (chatSubscribeResponse, error) {
	cleanID := strings.TrimSpace(sessID)
	if client == nil || cleanID == "" {
		return chatSubscribeResponse{}, nil
	}
	key := chatSubscribeKey{client: client, sessionID: cleanID}
	chatSubMu.Lock()
	if len(chatSubscribed) > 128 {
		for k := range chatSubscribed {
			if k.client == nil || k.client.Closed() {
				delete(chatSubscribed, k)
			}
		}
	}
	if !force && !includeLiveSnapshot {
		if _, ok := chatSubscribed[key]; ok && !client.Closed() {
			chatSubMu.Unlock()
			return chatSubscribeResponse{}, nil
		}
	}
	if !force && includeLiveSnapshot {
		if fl := chatSubInFlight[key]; fl != nil {
			chatSubMu.Unlock()
			select {
			case <-fl.done:
				return fl.res, fl.err
			case <-ctx.Done():
				return chatSubscribeResponse{}, ctx.Err()
			}
		}
		fl := &chatSubscribeFlight{done: make(chan struct{})}
		chatSubInFlight[key] = fl
		chatSubMu.Unlock()

		var res chatSubscribeResponse
		var err error
		func() {
			defer func() {
				chatSubMu.Lock()
				fl.res, fl.err = res, err
				delete(chatSubInFlight, key)
				if err == nil && !client.Closed() {
					chatSubscribed[key] = struct{}{}
				}
				close(fl.done)
				chatSubMu.Unlock()
			}()
			err = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{
				"session_id":            cleanID,
				"include_live_snapshot": true,
			}, &res)
		}()
		return res, err
	}
	chatSubMu.Unlock()

	params := map[string]any{"session_id": cleanID}
	if includeLiveSnapshot {
		params["include_live_snapshot"] = true
	}
	var res chatSubscribeResponse
	err := client.Call(ctx, rpcv1.MethodChatSubscribe, params, &res)
	if err == nil && !client.Closed() {
		chatSubMu.Lock()
		chatSubscribed[key] = struct{}{}
		chatSubMu.Unlock()
	}
	return res, err
}

func (sh *Shell) decodeRowAttachmentThumbsAsync(sess *chatui.SessionState, rows []*chatui.MessageRow) {
	if sh == nil || sess == nil || len(rows) == 0 || pendingChatUI.isClosed(sess) {
		return
	}
	type thumbJob struct {
		row   *chatui.MessageRow
		attID string
		path  string
	}
	var jobs []thumbJob
	for _, r := range rows {
		if r == nil || len(r.Attachments) == 0 {
			continue
		}
		for _, att := range r.Attachments {
			if att.Thumb != nil || att.Path == "" || !strings.HasPrefix(att.MimeType, "image/") {
				continue
			}
			jobs = append(jobs, thumbJob{row: r, attID: att.ID, path: att.Path})
		}
	}
	if len(jobs) == 0 {
		return
	}
	go func() {
		workers := 1
		if len(jobs) > 1 {
			workers = 2
		}
		jobCh := make(chan thumbJob, len(jobs))
		for _, job := range jobs {
			jobCh <- job
		}
		close(jobCh)
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for job := range jobCh {
					if sh.closed.Load() || pendingChatUI.isClosed(sess) {
						return
					}
					bmp := decodeImageAttachmentThumb(job.path)
					if bmp == nil {
						continue
					}
					j := job
					sh.postChatUI(sess, func() {
						target := sess.Row(j.row.ID)
						if target == nil {
							target = j.row
						}
						target.UpdateAttachmentThumb(j.attID, j.path, bmp)
					})
				}
			}()
		}
		wg.Wait()
	}()
}

func (sh *Shell) subscribeChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		startLiveGen := sh.wb.ade.chatLiveEventGen(sess)
		subRes, err := callChatSubscribeRPC(ctx, client, sess.SessionID, true, false)
		if err == nil && subRes.LiveSnapshot != nil && sh.wb.ade.chatLiveEventGen(sess) == startLiveGen {
			sh.wb.ade.applyWireEventToChatSession(sess, *subRes.LiveSnapshot)
		}
	}()
}

func (sh *Shell) hydrateChatHistoryAsync(sess *chatui.SessionState) {
	sh.hydrateChatHistoryWithTailAsync(sess, 0)
}

func (sh *Shell) hydrateChatHistoryWithTailAsync(sess *chatui.SessionState, initialTailMessages int) {
	if sess == nil {
		return
	}
	sh.hydrateChatHistoryForBotWithTailAsync(sess, sh.cachedBotIDForSession(sess.SessionID), initialTailMessages)
}

func (sh *Shell) hydrateChatHistoryForBotAsync(sess *chatui.SessionState, botID string) {
	sh.hydrateChatHistoryForBotWithTailAsync(sess, botID, 0)
}

func (sh *Shell) hydrateChatHistoryForBotWithTailAsync(sess *chatui.SessionState, botID string, initialTailMessages int) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		return
	}
	sh.postChatUI(sess, func() {
		sess.Hydrating.Set(true)
	})
	defer sh.postChatUI(sess, func() {
		sess.Hydrating.Set(false)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	waitChatForkSync(ctx, sess.SessionID)
	startLiveGen, startLiveFields, startOpts := sh.snapshotChatSyncMetaWithFields(sess)
	startQueueSeq := sh.chatQueueSeq(sess)
	subRes, _ := callChatSubscribeRPC(ctx, client, sess.SessionID, true, false)

	var (
		wg            sync.WaitGroup
		botRec        *rpcv1.BotRecord
		snap          wireSessionSnapshot
		hasSnap       bool
		page          chatHistoryPage
		hasPage       bool
		batch         mappedHistoryBatch
		promptPending *chatui.PromptRequest
		queueItems    []chatui.QueuedMessage
		queueRev      string
		hasQueue      bool
	)

	cleanBotID := strings.TrimSpace(botID)
	if cleanBotID == "" {
		cleanBotID = sh.cachedBotIDForSession(sess.SessionID)
	}
	if cleanBotID != "" {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			var rec rpcv1.BotRecord
			if err := client.Call(ctx, rpcv1.MethodBotGet, rpcv1.BotIDParams{BotID: id}, &rec); err == nil && rec.ID != "" {
				sh.cacheBotRecord(rec)
				botRec = &rec
				if b := botTabWorkspaceBinding(rec); b.EnvID != "" || b.WorkspaceDir != "" {
					sh.setChatSessionBinding(sess.SessionID, b)
					syncedRec := rec
					sh.postUI(func() { sh.syncBotChatTabBindings(syncedRec) })
				}
			}
		}(cleanBotID)
	}

	wg.Add(4)
	go func() {
		defer wg.Done()
		hasSnap = client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sess.SessionID}, &snap) == nil
	}()
	go func() {
		defer wg.Done()
		pageParams := map[string]any{
			"session_id": sess.SessionID,
			"limit":      defaultChatHistoryPageLimit,
		}
		if initialTailMessages > 0 {
			pageParams["tail_messages"] = initialTailMessages
		}
		hasPage = client.Call(ctx, rpcv1.MethodChatHistoryPage, pageParams, &page) == nil
		if hasPage && (len(page.Items) > 0 || page.LatestTurn != nil) {
			batch = mapHistoryPageToBatch(page, false)
		}
	}()
	go func() {
		defer wg.Done()
		var promptRes struct {
			Prompts []wirePendingPrompt `json:"prompts"`
		}
		if client.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{"session_id": sess.SessionID}, &promptRes) == nil {
			for _, wp := range promptRes.Prompts {
				if strings.EqualFold(strings.TrimSpace(wp.Status), "pending") || strings.TrimSpace(wp.Status) == "" {
					raw, _ := json.Marshal(wp)
					if req, _ := parseWirePromptRequest(journal.WireItem{
						ItemID:         wp.PromptID,
						Kind:           journal.ItemKindApproval,
						LifecycleState: "pending",
						PayloadJSON:    string(raw),
					}); req != nil {
						promptPending = req
						break
					}
				}
			}
		}
	}()
	go func() {
		defer wg.Done()
		if sh.chatQueueSeq(sess) == startQueueSeq {
			queueItems, queueRev, hasQueue = fetchChatQueueList(ctx, client, sess.SessionID)
		}
	}()
	wg.Wait()

	pendingPrompt := batch.pendingPrompt
	if promptPending != nil {
		pendingPrompt = promptPending
	}

	cursor := ""
	if page.BeforeSequence > 0 {
		cursor = fmt.Sprintf("%d", page.BeforeSequence)
	}
	if hasPage {
		sh.cacheChatHistoryCursor(sess, page.HasMoreBefore, cursor)
	}
	sh.wb.ade.discardEarlyChatBuffer(sess.SessionID)

	sh.postChatUI(sess, func() {
		curLiveGen, curLiveFields, curOpts := sh.snapshotChatSyncMetaWithFields(sess)
		liveSawBusy := curLiveFields.busy > startLiveFields.busy
		liveSawUsage := curLiveFields.usage > startLiveFields.usage
		liveSawPlan := curLiveFields.plan > startLiveFields.plan
		liveSawQueuePause := curLiveFields.queuePause > startLiveFields.queuePause
		liveSawPrompt := curLiveFields.prompt > startLiveFields.prompt
		if botRec != nil {
			if curOpts.perm == startOpts.perm {
				if perm, ok := parsePermissionModeValue(botRec.PermissionMode); ok {
					sess.PermissionMode.Set(perm)
				}
			}
			if curOpts.effort == startOpts.effort {
				if eff := strings.TrimSpace(botRec.Effort); eff != "" && strings.TrimSpace(sess.Effort.Peek()) == "" {
					sess.Effort.Set(eff)
				}
			}
			if curOpts.agent == startOpts.agent {
				if ag := chatui.CanonicalAgentID(botRec.Agent); ag != "" && strings.TrimSpace(sess.AgentID.Peek()) == "" {
					sess.AgentID.Set(ag)
					sess.AgentLabel.Set(chatui.AgentDisplayName(ag))
				}
			}
		}
		if hasSnap {
			if !isBotChatSessionID(sess.SessionID) {
				if snapTitle := strings.TrimSpace(snap.Session.Title); snapTitle != "" && !projects.IsGenericChatTitle(snapTitle) {
					sh.applyChatSessionTitleUI(sess.SessionID, snapTitle)
				}
			}
			if curOpts.agent == startOpts.agent {
				if ag := chatui.CanonicalAgentID(snap.Session.ProviderKind); ag != "" {
					sess.AgentID.Set(ag)
					sess.AgentLabel.Set(chatui.AgentDisplayName(ag))
					if loaded := chatui.CanonicalAgentID(sess.ModelsAgent.Peek()); loaded != "" && loaded != ag {
						sess.Models.Set(nil)
						sess.ModelsAgent.Set("")
						if sess.ModelsEnvID != nil {
							sess.ModelsEnvID.Set("")
						}
					}
					sh.syncOpenChatsToSidebar()
				}
			}
			if curOpts.perm == startOpts.perm {
				permRaw := firstNonEmptyString(snap.PermissionMode, snap.State.PermissionMode)
				if perm, ok := parsePermissionModeValue(permRaw); ok {
					sess.PermissionMode.Set(perm)
				}
			}
			if curOpts.model == startOpts.model {
				if m := strings.TrimSpace(snap.Model); m != "" {
					sess.ModelID.Set(m)
					sess.ModelLabel.Set(resolveModelDisplayLabel(sess.Models.Peek(), m, snap.ModelLabel))
				}
			}
			if curOpts.effort == startOpts.effort {
				if eff := strings.TrimSpace(snap.Effort); eff != "" {
					sess.Effort.Set(eff)
				}
			}
			if curOpts.fast == startOpts.fast {
				sess.FastMode.Set(snap.Fast)
			}
			if curOpts.planMode == startOpts.planMode {
				planOn := (snap.PlanMode || strings.EqualFold(strings.TrimSpace(snap.State.InteractionMode), "plan")) &&
					chatAgentSupportsPlanMode(sh.effectiveChatAgent(sess))
				sess.PlanMode.Set(planOn)
			}
			if !liveSawBusy {
				sess.Busy.Set(snap.Busy || strings.TrimSpace(snap.ActiveTurnItemID) != "")
				if snap.Compacting {
					sess.SetCompactingWithStart(true, parseWireTimestamp(snap.CompactingStartedAt))
				} else {
					sess.SetCompacting(false)
				}
			}
			if !liveSawUsage {
				usageRaw := strings.TrimSpace(string(snap.ContextUsage))
				if usageRaw == "" || usageRaw == "null" {
					usageRaw = snap.State.ContextUsageJSON
				}
				if u := parseWireContextUsage(usageRaw); u != nil {
					sess.ContextUsage.Set(u)
				}
			}
			if !liveSawPlan {
				if steps, ok := parseWirePlanSteps(string(snap.PlanSteps)); ok {
					sess.PlanSteps.Set(steps)
				}
			}
			if curOpts.goal == startOpts.goal {
				goalText := ""
				if snap.ThreadGoal != nil {
					goalText = strings.TrimSpace(snap.ThreadGoal.Text)
				} else if strings.TrimSpace(snap.State.ThreadGoalJSON) != "" {
					var g wireThreadGoal
					if json.Unmarshal([]byte(snap.State.ThreadGoalJSON), &g) == nil {
						goalText = strings.TrimSpace(g.Text)
					}
				}
				if goalText != "" {
					sess.ThreadGoal.Set(goalText)
				}
			}
			if !liveSawQueuePause && sh.chatQueueSeq(sess) == startQueueSeq {
				if qp, ok := parseQueuePauseSnapshot(snap.QueuePause, snap.State.QueuePauseJSON); ok {
					sess.QueuePause.Set(qp)
				}
			}
		}
		if hasPage {
			if sess.DeferOlderAutoLoad != nil {
				sess.DeferOlderAutoLoad.Set(initialTailMessages > 0 && page.HasMoreBefore)
			}
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			if len(batch.rows) > 0 {
				sess.PrependHistory(batch.rows, page.HasMoreBefore, cursor)
			} else {
				sess.HasOlderHistory.Set(page.HasMoreBefore)
				sess.OlderCursor.Set(cursor)
				sess.LoadingOlder.Set(false)
			}
			if len(page.Outline) > 0 {
				sess.SetHistoryOutline(buildWireOutlineEntries(page.Outline))
			}
			for _, note := range batch.trayNotices {
				sess.PushTrayNotice("", note)
			}
			reconcileHistoryTurnSummaries(sess, batch.settledMeta, batch.rows...)
			applyHistorySubagentsToSession(sess, batch, false)
			applyHistoryQuestionQAsToSession(sess, batch)
			if sess.History != nil {
				for _, prompt := range batch.userPrompts {
					sess.History.Push(prompt)
				}
			}
		}
		if pendingPrompt != nil && !liveSawPrompt {
			sess.ActivePrompt.Set(pendingPrompt)
		}
		if subRes.LiveSnapshot != nil && curLiveGen == startLiveGen {
			p := sh.wb.ade.prepareWireEvent(*subRes.LiveSnapshot)
			sh.wb.ade.recordChatLiveWireFields(sess, p)
			sh.wb.ade.bumpChatLiveEventGen(sess)
			applyPreparedWireEventUI(sess, p)
			if strings.TrimSpace(subRes.LiveSnapshot.CommandsJSON) != "" {
				sh.wb.ade.notifyChatCommandsUI(sess, subRes.LiveSnapshot.CommandsJSON)
			}
		}
		sh.syncReviewToolChangesForSession(sess, false)
		if hasQueue && sh.chatQueueSeq(sess) == startQueueSeq {
			sess.Queue.Set(queueItems)
			if sess.QueueRevision != nil {
				sess.QueueRevision.Set(queueRev)
			}
		}
		if hasSnap && (strings.TrimSpace(snap.Session.ProviderKind) != "" || strings.TrimSpace(snap.Model) != "") {
			effAgent := chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
			if effAgent != "" && sh.chatModelsNeedFetch(sess, effAgent) {
				sh.fetchChatModelsAsyncWithOptions(sess, effAgent, false, false, true)
			}
		}
	})
	if hasPage && len(batch.rows) > 0 {
		sh.decodeRowAttachmentThumbsAsync(sess, batch.rows)
	}
}

func (sh *Shell) loadOlderChatHistoryAsync(sess *chatui.SessionState, cursor string, limit int) {
	if sess == nil {
		return
	}
	clearLoading := func() {
		sh.postChatUI(sess, func() {
			sess.LoadingOlder.Set(false)
		})
	}
	beforeSeq, err := strconv.ParseInt(strings.TrimSpace(cursor), 10, 64)
	if err != nil || beforeSeq <= 0 || sh.wb == nil || sh.wb.ade == nil {
		clearLoading()
		return
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		clearLoading()
		return
	}
	if limit <= 0 {
		limit = 100
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var page chatHistoryPage
		callErr := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
			"session_id":      sess.SessionID,
			"before_sequence": beforeSeq,
			"limit":           limit,
		}, &page)
		if callErr != nil {
			clearLoading()
			return
		}
		batch := mapHistoryItemsToBatch(page.Items, false)
		nextCursor := ""
		if page.BeforeSequence > 0 {
			nextCursor = fmt.Sprintf("%d", page.BeforeSequence)
		}
		sh.cacheChatHistoryCursor(sess, page.HasMoreBefore, nextCursor)
		sh.postChatUI(sess, func() {
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			sess.PrependHistory(batch.rows, page.HasMoreBefore, nextCursor)
			reconcileHistoryTurnSummaries(sess, batch.settledMeta, batch.rows...)
			applyHistorySubagentsToSession(sess, batch, true)
			applyHistoryQuestionQAsToSession(sess, batch)
		})
		if len(batch.rows) > 0 {
			sh.decodeRowAttachmentThumbsAsync(sess, batch.rows)
		}
	}()
}

func (sh *Shell) jumpToOutlineAsync(sess *chatui.SessionState, entry chatui.OutlineEntry) {
	if sess == nil || strings.TrimSpace(entry.MessageID) == "" {
		return
	}
	if sess.Row(entry.MessageID) != nil {
		sess.RevealRow(entry.MessageID)
		return
	}
	if !sess.HasOlderHistory.Peek() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		return
	}
	startCursor := strings.TrimSpace(sess.OlderCursor.Peek())
	go func() {
		ctx, cancel := context.WithTimeout(sh.lifecycleCtx(), 10*time.Second)
		defer cancel()
		cursorStr := startCursor
		var (
			pages       [][]chatHistoryItem
			totalItems  int
			lastHasMore bool
			lastCursor  string
			found       bool
		)
		for pageNum := 0; pageNum < 40; pageNum++ {
			if sh.closed.Load() || pendingChatUI.isClosed(sess) {
				return
			}
			beforeSeq, err := strconv.ParseInt(cursorStr, 10, 64)
			if err != nil || beforeSeq <= 0 {
				break
			}
			var page chatHistoryPage
			if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
				"session_id":      sess.SessionID,
				"before_sequence": beforeSeq,
				"limit":           defaultChatHistoryPageLimit,
			}, &page); err != nil {
				break
			}
			nextCursor := ""
			if page.BeforeSequence > 0 {
				nextCursor = fmt.Sprintf("%d", page.BeforeSequence)
			}
			lastHasMore = page.HasMoreBefore
			lastCursor = nextCursor
			if len(page.Items) > 0 {
				pages = append(pages, page.Items)
				totalItems += len(page.Items)
				for _, it := range page.Items {
					if it.ItemID == entry.MessageID {
						found = true
						break
					}
				}
			}
			if found || !page.HasMoreBefore || nextCursor == "" || nextCursor == cursorStr {
				break
			}
			cursorStr = nextCursor
		}
		if len(pages) == 0 || sh.closed.Load() || pendingChatUI.isClosed(sess) {
			return
		}
		mergedItems := make([]chatHistoryItem, 0, totalItems)
		for i := len(pages) - 1; i >= 0; i-- {
			mergedItems = append(mergedItems, pages[i]...)
		}
		batch := mapHistoryItemsToBatch(mergedItems, false)
		sh.cacheChatHistoryCursor(sess, lastHasMore, lastCursor)
		sh.postChatUI(sess, func() {
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			sess.PrependHistory(batch.rows, lastHasMore, lastCursor)
			reconcileHistoryTurnSummaries(sess, batch.settledMeta, batch.rows...)
			applyHistorySubagentsToSession(sess, batch, true)
			applyHistoryQuestionQAsToSession(sess, batch)
			if found {
				sess.RevealRow(entry.MessageID)
			}
		})
		if len(batch.rows) > 0 {
			sh.decodeRowAttachmentThumbsAsync(sess, batch.rows)
		}
	}()
}

func (sh *Shell) snapshotHistoryCursorSafe(sess *chatui.SessionState) (bool, string) {
	if sess == nil {
		return false, ""
	}
	if ui.Current() != nil {
		hasOlder := sess.HasOlderHistory.Peek()
		cursor := strings.TrimSpace(sess.OlderCursor.Peek())
		sh.cacheChatHistoryCursor(sess, hasOlder, cursor)
		return hasOlder, cursor
	}
	if hasOlder, cursor, ok := sh.getChatHistoryCursorCache(sess); ok {
		return hasOlder, cursor
	}
	if !sess.HasMountedContext() && sh.uiCtx.Live() == nil {
		return false, ""
	}
	type snap struct {
		hasOlder bool
		cursor   string
	}
	ch := make(chan snap, 1)
	if !sh.postChatUI(sess, func() {
		hasOlder := sess.HasOlderHistory.Peek()
		cursor := strings.TrimSpace(sess.OlderCursor.Peek())
		sh.cacheChatHistoryCursor(sess, hasOlder, cursor)
		ch <- snap{hasOlder: hasOlder, cursor: cursor}
	}) {
		hasOlder, cursor, _ := sh.getChatHistoryCursorCache(sess)
		return hasOlder, cursor
	}
	timer := time.NewTimer(150 * time.Millisecond)
	defer timer.Stop()
	select {
	case res := <-ch:
		return res.hasOlder, res.cursor
	case <-timer.C:
		hasOlder, cursor, _ := sh.getChatHistoryCursorCache(sess)
		return hasOlder, cursor
	}
}

func (sh *Shell) searchChatHistory(sess *chatui.SessionState, query, _ string) []chatui.FindMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if sess == nil || q == "" || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	hasOlder, cursorStr := sh.snapshotHistoryCursorSafe(sess)
	if !hasOlder || cursorStr == "" {
		return nil
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var pages [][]chatHistoryItem
	for pageNum := 0; pageNum < 5; pageNum++ {
		beforeSeq, err := strconv.ParseInt(cursorStr, 10, 64)
		if err != nil || beforeSeq <= 0 || ctx.Err() != nil {
			break
		}
		var page chatHistoryPage
		if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
			"session_id":      sess.SessionID,
			"before_sequence": beforeSeq,
			"limit":           defaultChatHistoryPageLimit,
		}, &page); err != nil || len(page.Items) == 0 {
			break
		}
		pages = append(pages, page.Items)
		if !page.HasMoreBefore || page.BeforeSequence <= 0 {
			break
		}
		next := fmt.Sprintf("%d", page.BeforeSequence)
		if next == cursorStr {
			break
		}
		cursorStr = next
	}

	var hits []chatui.FindMatch
	for pi := len(pages) - 1; pi >= 0; pi-- {
		batch := mapHistoryItemsToBatch(pages[pi], false)
		for _, row := range batch.rows {
			if row == nil {
				continue
			}
			hits = append(hits, chatui.ScanRowMatches(row, q)...)
		}
	}
	return hits
}

func (sh *Shell) resetChatComposerForSend(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
	sess.Busy.Set(true)
	sess.ActivityLine.Set(sh.T(i18n.KeyShellSending))
	if sess.FollowingEnd != nil {
		sess.FollowingEnd.Set(true)
	}
	sess.ScrollToEnd()
}

func (sh *Shell) clearChatComposerDraftOnly(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
}

func (sh *Shell) effectiveChatAgent(sess *chatui.SessionState) string {
	raw := firstNonEmptyString(sess.AgentID.Peek(), sh.Settings().EffectiveChatDefaultAgent(), "codex")
	if canon := chatui.CanonicalAgentID(raw); canon != "" {
		return canon
	}
	return "codex"
}

func formatDispatchedPromptText(text string, reply *chatui.ReplyTarget, quote *chatui.SelectionQuote) string {
	var parts []string
	if reply != nil {
		excerpt := strings.TrimSpace(reply.Excerpt)
		if excerpt != "" {
			who := strings.TrimSpace(reply.AgentLabel)
			if who == "" {
				if reply.Author == chatui.RoleUser {
					who = "user"
				} else {
					who = "assistant"
				}
			}
			lines := strings.Split(excerpt, "\n")
			quoted := make([]string, 0, len(lines)+1)
			quoted = append(quoted, fmt.Sprintf("> Replying to %s:", who))
			for _, ln := range lines {
				quoted = append(quoted, "> "+ln)
			}
			parts = append(parts, strings.Join(quoted, "\n"))
		}
	}
	if quote != nil && strings.TrimSpace(quote.Text) != "" {
		header := ""
		if src := strings.TrimSpace(quote.SourcePath); src != "" {
			if quote.LineStart > 0 && quote.LineEnd >= quote.LineStart {
				header = fmt.Sprintf("`%s:L%d-L%d`\n", src, quote.LineStart, quote.LineEnd)
			} else if quote.LineStart > 0 {
				header = fmt.Sprintf("`%s:L%d`\n", src, quote.LineStart)
			} else {
				header = fmt.Sprintf("`%s`\n", src)
			}
		}
		parts = append(parts, header+"```\n"+strings.TrimRight(quote.Text, "\n")+"\n```")
	}
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		parts = append(parts, trimmed)
	}
	return strings.Join(parts, "\n\n")
}

func (sh *Shell) handleLocalSlashCommand(sess *chatui.SessionState, payload chatui.SendPayload) (bool, chatui.SendPayload) {
	if sess == nil || len(payload.Attachments) > 0 {
		return false, payload
	}
	trimmed := strings.TrimSpace(payload.Text)
	if !strings.HasPrefix(trimmed, "/") {
		return false, payload
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false, payload
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	switch cmd {
	case "/plan":
		if !chatAgentSupportsPlanMode(sh.effectiveChatAgent(sess)) {
			return false, payload
		}
		if rest == "" || strings.EqualFold(rest, "on") || strings.EqualFold(rest, "off") {
			next := !sess.PlanMode.Peek()
			if strings.EqualFold(rest, "on") {
				next = true
			} else if strings.EqualFold(rest, "off") {
				next = false
			}
			prev := sess.PlanMode.Peek()
			sh.bumpChatLocalOptGen(sess, "plan_mode")
			sess.PlanMode.Set(next)
			sh.clearChatComposerDraftOnly(sess)
			sh.updateChatSessionOptionsAsync(sess, map[string]any{"plan_mode": next}, func() {
				sess.PlanMode.Set(prev)
			})
			return true, payload
		}
		prev := sess.PlanMode.Peek()
		sh.bumpChatLocalOptGen(sess, "plan_mode")
		sess.PlanMode.Set(true)
		sh.updateChatSessionOptionsAsync(sess, map[string]any{"plan_mode": true}, func() {
			sess.PlanMode.Set(prev)
		})
		payload.Text = rest
		payload.PlanMode = true
		return false, payload
	case "/model":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			sh.openChatModelPicker(sess)
			return true, payload
		}
		return false, payload
	case "/new":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			if botID, _, isBot := sh.botForSessionID(sess.SessionID); isBot {
				newChatID := newDesktopChatSessionID("s")
				sh.OpenBotChatTab(botID, newChatID, "", true)
			} else {
				sh.openNewChatInheritingSession(sess)
			}
			return true, payload
		}
		return false, payload
	case "/clear":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			sh.clearChatSessionAsync(sess)
			return true, payload
		}
		return false, payload
	case "/compact":
		sh.clearChatComposerDraftOnly(sess)
		sh.compactChatSessionAsync(sess, rest, payload)
		return true, payload
	default:
		return false, payload
	}
}

func (sh *Shell) compactChatSessionAsync(sess *chatui.SessionState, instructions string, fallbackPayload chatui.SendPayload) {
	if sess == nil {
		return
	}
	if sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		sh.sendChatPayloadWithLocal(sess, fallbackPayload, false)
		return
	}
	sess.SetCompacting(true)
	sh.wb.ade.bumpChatLiveBusy(sess)
	sh.wb.ade.SetDrainingSessionCompacting(sess.SessionID, true)
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			sh.wb.ade.SetDrainingSessionCompacting(sess.SessionID, false)
			sh.postChatUI(sess, func() {
				sess.SetCompacting(false)
				sh.sendChatPayloadWithLocal(sess, fallbackPayload, false)
			})
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var res struct {
			Supported      bool   `json:"supported"`
			Compacted      bool   `json:"compacted"`
			InProgress     bool   `json:"in_progress"`
			FallbackPrompt bool   `json:"fallback_prompt"`
			Detail         string `json:"detail"`
		}
		err := client.Call(ctx, rpcv1.MethodChatSessionCompact, map[string]any{
			"session_id":   sess.SessionID,
			"instructions": instructions,
		}, &res)
		if err != nil {
			sh.wb.ade.SetDrainingSessionCompacting(sess.SessionID, false)
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound {
				sh.postChatUI(sess, func() { sh.sendChatPayloadWithLocal(sess, fallbackPayload, false) })
				return
			}
			sh.postChatUI(sess, func() { sess.SetCompacting(false) })
			sh.setChatNotice(sess, sh.T(i18n.KeyShellSaveFailed)+err.Error())
			return
		}
		if res.FallbackPrompt {
			sh.wb.ade.SetDrainingSessionCompacting(sess.SessionID, false)
			sh.postChatUI(sess, func() { sh.sendChatPayloadWithLocal(sess, fallbackPayload, false) })
			return
		}
		if !res.InProgress {
			sh.wb.ade.SetDrainingSessionCompacting(sess.SessionID, false)
			sh.postChatUI(sess, func() { sess.SetCompacting(false) })
		}
		if !res.Compacted && strings.TrimSpace(res.Detail) != "" {
			sh.setChatNotice(sess, strings.TrimSpace(res.Detail))
		}
	}()
}

func (sh *Shell) clearChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	applyClearedLocal := func(dividerID string) {
		sess.ContextUsage.Set(nil)
		sess.PlanSteps.Set(nil)
		sess.DismissWorkerDock()
		settleChatSessionStreamingRows(sess, false)
		if dividerID != "" && sess.Row(dividerID) != nil {
			return
		}
		notice := chatui.NewMessageRow(dividerID, "", chatui.RoleSystem, "", false)
		notice.NoticeKind = "cleared"
		sess.AppendRow(notice)
	}
	if sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		sh.releaseChatSwarm(sess.SessionID)
		applyClearedLocal("")
		return
	}
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			sh.releaseChatSwarm(sess.SessionID)
			sh.postChatUI(sess, func() { applyClearedLocal("") })
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var res struct {
			DividerItemID string `json:"divider_item_id"`
			ItemID        string `json:"item_id"`
		}
		err := client.Call(ctx, rpcv1.MethodChatSessionClear, map[string]any{"session_id": sess.SessionID}, &res)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && (rpcErr.Code == rpcv1.CodeNotFound || rpcErr.Code == rpcv1.CodeMethodNotFound) {
				sh.releaseChatSwarm(sess.SessionID)
				sh.postChatUI(sess, func() { applyClearedLocal("") })
				return
			}
			sh.setChatNotice(sess, sh.T(i18n.KeyShellSaveFailed)+err.Error())
			return
		}
		sh.releaseChatSwarm(sess.SessionID)
		dividerID := firstNonEmptyString(res.DividerItemID, res.ItemID)
		sh.postChatUI(sess, func() {
			applyClearedLocal(dividerID)
		})
		sh.syncChatQueueAndPauseUI(ctx, client, sess, chatQueueRollback{}, "")
	}()
}

func (sh *Shell) sendChatPayload(sess *chatui.SessionState, payload chatui.SendPayload) {
	sh.sendChatPayloadWithLocal(sess, payload, true)
}

func (sh *Shell) sendChatPayloadWithLocal(sess *chatui.SessionState, payload chatui.SendPayload, runLocal bool) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	if runLocal {
		if handled, updated := sh.handleLocalSlashCommand(sess, payload); handled {
			return
		} else {
			payload = updated
		}
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" && len(payload.Attachments) == 0 {
		return
	}
	dispatchedText := formatDispatchedPromptText(text, payload.Reply, payload.Quote)
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	optimisticAppended := false
	provider := sh.effectiveChatAgent(sess)
	title := sh.persistedCreateChatTitle(sess, provider)
	wsRoot := sh.chatSessionWorkspaceDir(sess)
	autoTitle := sh.snapshotBotAutoTitleTarget(sess.SessionID)

	if payload.Mode == chatui.DeliveryQueue {
		sh.clearChatComposerDraftOnly(sess)
	} else {
		displayText := text
		if displayText == "" {
			displayText = sh.formatAttachmentSummary(payload.Attachments)
		}
		userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, displayText, false)
		if len(payload.Attachments) > 0 {
			userRow.Attachments = slices.Clone(payload.Attachments)
		}
		if payload.Reply != nil {
			copied := *payload.Reply
			userRow.Reply = &copied
		}
		sess.DismissWorkerDock()
		sess.AppendRow(userRow)
		optimisticAppended = true
		sh.resetChatComposerForSend(sess)
		sh.syncReviewToolChangesForSession(sess, false)
	}

	go sh.dispatchChatPayloadAsync(sess, msgID, optimisticAppended, dispatchedText, payload, provider, title, wsRoot, autoTitle)
}

func (sh *Shell) formatAttachmentSummary(atts []chatui.Attachment) string {
	names := make([]string, 0, len(atts))
	for _, att := range atts {
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = strings.TrimSpace(filepath.Base(att.Path))
		}
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return sh.T(i18n.KeyShellAttachment)
	}
	return sh.Tf(i18n.KeyShellAttachedS, strings.Join(names, ", "))
}

func (sh *Shell) dispatchChatPayloadAsync(
	sess *chatui.SessionState,
	msgID string,
	optimisticAppended bool,
	text string,
	payload chatui.SendPayload,
	provider string,
	title string,
	wsRoot string,
	autoTitle botAutoTitleTarget,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client := sh.wb.ade.DrainingClientForSession(sess.SessionID)
	if client == nil {
		var err error
		client, err = sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellDaemonUnavailable)+err.Error())
			return
		}
	}

	waitChatForkSync(ctx, sess.SessionID)
	binding, _ := sh.chatSessionBinding(sess.SessionID)
	effectivePerm := normalizeChatPermissionMode(provider, payload.PermissionMode)

	if err := ensureRemoteChatSession(
		ctx, client, sess.SessionID, wsRoot, binding.WorkspaceID, binding.EnvID, provider, string(effectivePerm), title,
	); err != nil {
		sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellCreateChatSessionFailed)+err.Error())
		return
	}
	_, _ = callChatSubscribeRPC(ctx, client, sess.SessionID, false, false)
	if binding.WorkspaceID != "" {
		sh.scheduleProjectsCatalogRefresh()
	}
	sh.maybeAutoTitleBotSession(ctx, client, autoTitle, strings.TrimSpace(payload.Text))

	type tempSwap struct {
		oldPath string
		newPath string
	}
	var uploadedTemps []tempSwap
	var uploaded []rpcv1.ChatAttachmentRef
	if len(payload.Attachments) > 0 {
		uploaded = make([]rpcv1.ChatAttachmentRef, 0, len(payload.Attachments))
		for _, att := range payload.Attachments {
			uploadParams := rpcv1.ChatAttachmentUploadParams{
				SessionID:  sess.SessionID,
				Name:       strings.TrimSpace(att.Name),
				SourcePath: strings.TrimSpace(att.Path),
			}
			var upRes rpcv1.ChatAttachmentUploadResult
			err := client.Call(ctx, rpcv1.MethodChatAttachmentUpload, uploadParams, &upRes)
			if err != nil {
				var rpcErr *rpcv1.Error
				if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound {
					uploaded = append(uploaded, rpcv1.ChatAttachmentRef{
						ID:        att.ID,
						Name:      att.Name,
						Path:      att.Path,
						MimeType:  att.MimeType,
						SizeBytes: att.SizeBytes,
					})
					continue
				}
				sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellAttachmentUploadFailed)+err.Error())
				return
			}
			ref := upRes.Attachment
			if strings.TrimSpace(ref.Path) == "" {
				ref.Path = att.Path
			}
			if strings.TrimSpace(ref.Name) == "" {
				ref.Name = att.Name
			}
			if sh.isTempAttachmentPath(att.Path) && ref.Path != "" && ref.Path != att.Path {
				uploadedTemps = append(uploadedTemps, tempSwap{oldPath: att.Path, newPath: ref.Path})
			}
			uploaded = append(uploaded, ref)
		}
	}

	method := rpcv1.MethodChatSessionSend
	mode := "queue"
	if payload.Mode == chatui.DeliverySteer {
		method = rpcv1.MethodChatSessionSteer
		mode = "steer"
	}
	sendParams := map[string]any{
		"session_id":      sess.SessionID,
		"message_id":      msgID,
		"text":            text,
		"mode":            mode,
		"permission_mode": string(effectivePerm),
		"model":           strings.TrimSpace(payload.ModelID),
		"effort":          strings.TrimSpace(payload.Effort),
		"fast":            payload.FastMode,
		"plan_mode":       payload.PlanMode,
	}
	if payload.Mode == chatui.DeliverySteer {
		sendParams["child_ready"] = true
	}
	if len(uploaded) > 0 {
		sendParams["attachments"] = uploaded
	}
	var sendRes struct {
		Admission struct {
			Outcome string `json:"outcome"`
		} `json:"admission"`
		TurnRunning bool `json:"turn_running"`
	}
	if err := client.Call(ctx, method, sendParams, &sendRes); err != nil {
		sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellSendFailed)+err.Error())
		return
	}
	if len(uploadedTemps) > 0 {
		if optimisticAppended {
			swaps := uploadedTemps
			sh.postChatUI(sess, func() {
				if row := sess.Row(msgID); row != nil {
					for _, sw := range swaps {
						row.UpdateAttachmentPath(sw.oldPath, sw.newPath)
					}
				}
			})
		}
		for _, sw := range uploadedTemps {
			sh.cleanupTempAttachmentPath(sw.oldPath)
		}
	}
	if sendRes.Admission.Outcome == "queued" {
		turnRunning := sendRes.TurnRunning
		sh.postChatUI(sess, func() {
			if optimisticAppended {
				removeTrailingRowIfID(sess, msgID)
			}
			sess.SetCompacting(false)
			sess.Busy.Set(turnRunning)
			if !turnRunning {
				sess.ActivityLine.Set("")
			}
		})
		sh.refreshChatQueueUI(ctx, client, sess)
	}
}

func removeTrailingRowIfID(sess *chatui.SessionState, msgID string) {
	if sess == nil || msgID == "" {
		return
	}
	rows := sess.Rows.Peek()
	if len(rows) > 0 && rows[len(rows)-1] != nil && rows[len(rows)-1].ID == msgID {
		sess.RemoveRowsAfter(msgID, true)
	}
}

func ensureRemoteChatSession(
	ctx context.Context,
	client *ipc.Client,
	sessionID, wsRoot, workspaceID, envID, provider, permMode, title string,
) error {
	err := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sessionID}, nil)
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code != rpcv1.CodeNotFound {
		return err
	}
	params := map[string]any{
		"id":            sessionID,
		"workspace_dir": wsRoot,
		"provider_kind": provider,
		"title":         title,
	}
	if cleanPerm := strings.TrimSpace(permMode); cleanPerm != "" {
		params["permission_mode"] = cleanPerm
	}
	if cleanWS := strings.TrimSpace(workspaceID); cleanWS != "" {
		params["workspace_id"] = cleanWS
	}
	if cleanEnv := strings.TrimSpace(envID); cleanEnv != "" {
		params["env_id"] = cleanEnv
		if distro, ok := strings.CutPrefix(cleanEnv, "wsl:"); ok && strings.TrimSpace(distro) != "" {
			params["wsl_distro"] = strings.TrimSpace(distro)
		}
	}
	err = client.Call(ctx, rpcv1.MethodChatSessionCreate, params, nil)
	if err != nil {
		var cerr *rpcv1.Error
		if errors.As(err, &cerr) && cerr.Code == rpcv1.CodeOperationConflict {
			return nil
		}
		return err
	}
	return nil
}

func (sh *Shell) openNewChatInheritingSession(src *chatui.SessionState) string {
	if src == nil {
		return sh.OpenChatTab("")
	}
	binding, ok := sh.chatSessionBinding(src.SessionID)
	if !ok && sh.chatTabs != nil {
		if entry, _, found := findChatTab(sh.chatTabs.Peek(), chatTabPrefix+src.SessionID); found &&
			(entry.WorkspaceID != "" || entry.ProjectID != "" || entry.EnvID != "" || entry.WorkspaceDir != "") {
			binding = tabWorkspaceBinding{
				ProjectID:    entry.ProjectID,
				WorkspaceID:  entry.WorkspaceID,
				EnvID:        entry.EnvID,
				WorkspaceDir: entry.WorkspaceDir,
			}
			ok = true
		}
	}
	if !ok {
		return sh.OpenChatTab("")
	}
	agent := chatui.CanonicalAgentID(src.AgentID.Peek())
	if agent == "" {
		agent = sh.Settings().EffectiveChatDefaultAgent()
	}
	if binding.WorkspaceID != "" || binding.ProjectID != "" {
		proj, ws, env := sh.resolveBindingTarget(binding)
		if env.Kind == coreprojects.EnvKindSSH {
			if sh.wb != nil && sh.wb.projectsState != nil {
				sh.wb.projectsState.Notice.Set(sh.T(i18n.KeyShellSshWorkspacesUseTerminalCli))
			}
			_, _ = sh.OpenTerminalTabForWorkspace(proj, ws, env, "")
			return ""
		}
		return sh.OpenChatTabForWorkspace(proj, ws, env, agent, "", "", "")
	}
	if binding.EnvID != "" || binding.WorkspaceDir != "" {
		cp := binding
		return sh.openChatTabWithOptions("", chatOpenOptions{
			Binding: &cp,
			AgentID: agent,
		})
	}
	return sh.OpenChatTab("")
}

func (sh *Shell) failChatSendWithRestore(
	sess *chatui.SessionState,
	msgID string,
	optimisticAppended bool,
	payload chatui.SendPayload,
	msg string,
) {
	sh.postChatUI(sess, func() {
		if optimisticAppended {
			removeTrailingRowIfID(sess, msgID)
		}
		if sess.Draft != nil && strings.TrimSpace(sess.Draft.String()) == "" && payload.Text != "" {
			sess.Draft.Set(payload.Text)
		}
		if len(sess.Attachments.Peek()) == 0 && len(payload.Attachments) > 0 {
			sess.Attachments.Set(slices.Clone(payload.Attachments))
		}
		if sess.ReplyTarget.Peek() == nil && payload.Reply != nil {
			copied := *payload.Reply
			sess.SetReplyTarget(&copied)
		}
		if sess.SelectionQuote.Peek() == nil && payload.Quote != nil {
			copied := *payload.Quote
			sess.SetSelectionQuote(&copied)
		}
		sess.SetCompacting(false)
		sess.Busy.Set(false)
		sess.ActivityLine.Set("")
		sess.Notice.Set(msg)
	})
}

func chatOptGensMatchFields(start, cur chatOptGens, fields map[string]any) bool {
	for k := range fields {
		switch k {
		case "agent", "provider_kind":
			if cur.agent != start.agent {
				return false
			}
		case "permission_mode":
			if cur.perm != start.perm {
				return false
			}
		case "model":
			if cur.model != start.model {
				return false
			}
		case "effort":
			if cur.effort != start.effort {
				return false
			}
		case "fast":
			if cur.fast != start.fast {
				return false
			}
		case "plan_mode":
			if cur.planMode != start.planMode {
				return false
			}
		case "thread_goal":
			if cur.goal != start.goal {
				return false
			}
		}
	}
	return true
}

func (sh *Shell) updateChatSessionOptionsAsync(
	sess *chatui.SessionState,
	fields map[string]any,
	rollback func(),
) {
	if sess == nil || len(fields) == 0 || sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		return
	}
	_, startOpts := sh.snapshotChatSyncMeta(sess)
	params := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		params[k] = v
	}
	params["session_id"] = sess.SessionID
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := client.Call(ctx, rpcv1.MethodChatSessionUpdate, params, nil)
		if err == nil {
			if binding, ok := sh.chatSessionBinding(sess.SessionID); ok && binding.WorkspaceID != "" {
				sh.scheduleProjectsCatalogRefresh()
			}
			if _, hasTitle := fields["title"]; hasTitle {
				sh.postChatUI(sess, sh.syncOpenChatsToSidebar)
			}
			return
		}
		var rpcErr *rpcv1.Error
		if errors.As(err, &rpcErr) && (rpcErr.Code == rpcv1.CodeNotFound || rpcErr.Code == rpcv1.CodeMethodNotFound) {
			return
		}
		sh.postChatUI(sess, func() {
			_, curOpts := sh.snapshotChatSyncMeta(sess)
			if rollback != nil && chatOptGensMatchFields(startOpts, curOpts, fields) {
				rollback()
			}
			sess.Notice.Set(sh.T(i18n.KeyShellSaveFailed) + err.Error())
		})
	}()
}

func (sh *Shell) fetchQueueRevisionForRPC(ctx context.Context, client *ipc.Client, sessID, cachedRev string) (string, error) {
	if clean := strings.TrimSpace(cachedRev); clean != "" {
		return clean, nil
	}
	var qRes struct {
		QueueRevision string `json:"queue_revision"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sessID}, &qRes); err != nil {
		return "", err
	}
	return strings.TrimSpace(qRes.QueueRevision), nil
}

func fetchChatQueuePause(ctx context.Context, client *ipc.Client, sessID string) (chatui.QueuePauseState, bool) {
	if client == nil || client.Closed() {
		return chatui.QueuePauseState{}, false
	}
	var snap wireSessionSnapshot
	if err := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sessID}, &snap); err != nil {
		return chatui.QueuePauseState{}, false
	}
	return parseQueuePauseSnapshot(snap.QueuePause, snap.State.QueuePauseJSON)
}

func fetchChatQueueList(ctx context.Context, client *ipc.Client, sessID string) ([]chatui.QueuedMessage, string, bool) {
	if client == nil || client.Closed() {
		return nil, "", false
	}
	var qRes struct {
		QueueRevision string `json:"queue_revision"`
		Cards         []struct {
			MessageID    string `json:"message_id"`
			State        string `json:"state"`
			DeliveryMode string `json:"delivery_mode"`
			HoldReason   string `json:"hold_reason"`
			TargetAgent  string `json:"target_agent"`
			PayloadJSON  string `json:"payload_json"`
		} `json:"cards"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sessID}, &qRes); err != nil {
		return nil, "", false
	}
	items := make([]chatui.QueuedMessage, 0, len(qRes.Cards))
	for _, c := range qRes.Cards {
		items = append(items, chatui.QueuedMessage{
			ID:           c.MessageID,
			Text:         extractJSONTextField(c.PayloadJSON),
			TargetAgent:  c.TargetAgent,
			DeliveryMode: chatui.DeliveryMode(c.DeliveryMode),
			State:        c.State,
			HoldReason:   c.HoldReason,
		})
	}
	return items, strings.TrimSpace(qRes.QueueRevision), true
}

func (sh *Shell) steerQueuedChatAsync(sess *chatui.SessionState, messageID string) {
	cleanID := strings.TrimSpace(messageID)
	if sess == nil || cleanID == "" {
		return
	}
	busy := sess.Busy.Peek()
	cachedRev := ""
	if sess.QueueRevision != nil {
		cachedRev = strings.TrimSpace(sess.QueueRevision.Peek())
	}
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		var snap wireSessionSnapshot
		hasSnap := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sess.SessionID}, &snap) == nil
		activeTurn := ""
		if hasSnap {
			activeTurn = strings.TrimSpace(firstNonEmptyString(snap.ActiveTurnItemID, snap.State.ActiveTurnItemID))
		}
		if activeTurn != "" || (busy && (!hasSnap || snap.Busy)) {
			params := map[string]any{
				"session_id":  sess.SessionID,
				"message_id":  cleanID,
				"child_ready": true,
			}
			if activeTurn != "" {
				params["live_turn_item_id"] = activeTurn
			}
			return client.Call(ctx, rpcv1.MethodChatQueueSteer, params, nil)
		}
		rev, err := sh.fetchQueueRevisionForRPC(ctx, client, sess.SessionID, "")
		if err != nil {
			rev = cachedRev
		}
		err = client.Call(ctx, rpcv1.MethodChatQueueSendAll, map[string]any{
			"session_id":        sess.SessionID,
			"expected_revision": rev,
			"message_ids":       []string{cleanID},
		}, nil)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound {
				return client.Call(ctx, rpcv1.MethodChatQueueSteer, map[string]any{
					"session_id":  sess.SessionID,
					"message_id":  cleanID,
					"child_ready": true,
				}, nil)
			}
			return err
		}
		return nil
	})
}

func (sh *Shell) stopChatWorkerAsync(sess *chatui.SessionState, workerID string) {
	cleanID := strings.TrimSpace(workerID)
	if sess == nil || cleanID == "" {
		return
	}
	workers := slices.Clone(sess.Workers.Peek())
	for i := range workers {
		if workers[i].ID == cleanID {
			workers[i].Status = "stopped"
			workers[i].NeedsAttention = false
			break
		}
	}
	sess.Workers.Set(workers)
	if sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		return
	}
	botID := sh.botIDForSession(sess)
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		params := map[string]any{"worker_id": cleanID}
		if botID != "" {
			params["bot_id"] = botID
		}
		_ = client.Call(ctx, rpcv1.MethodBotOrchWorkerStop, params, nil)
	}()
}

func (sh *Shell) refreshChatQueueUI(ctx context.Context, client *ipc.Client, sess *chatui.SessionState) {
	if sess == nil || client == nil || client.Closed() {
		return
	}
	seq := sh.bumpChatQueueSeq(sess)
	items, rev, ok := fetchChatQueueList(ctx, client, sess.SessionID)
	if !ok {
		return
	}
	sh.postChatUI(sess, func() {
		if sh.chatQueueSeq(sess) != seq {
			return
		}
		sess.Queue.Set(items)
		if sess.QueueRevision != nil {
			sess.QueueRevision.Set(rev)
		}
	})
}

func (sh *Shell) syncChatQueueAndPauseUI(
	ctx context.Context,
	client *ipc.Client,
	sess *chatui.SessionState,
	rb chatQueueRollback,
	notice string,
) {
	if sess == nil || client == nil || client.Closed() {
		return
	}
	seq := sh.bumpChatQueueSeq(sess)
	items, rev, hasQueue := fetchChatQueueList(ctx, client, sess.SessionID)
	qp, hasPause := fetchChatQueuePause(ctx, client, sess.SessionID)
	sh.postChatUI(sess, func() {
		if sh.chatQueueSeq(sess) == seq {
			if hasQueue {
				sess.Queue.Set(items)
				if sess.QueueRevision != nil {
					sess.QueueRevision.Set(rev)
				}
			} else if notice != "" && rb.hasQueue {
				sess.Queue.Set(slices.Clone(rb.queue))
			}
			if hasPause {
				sess.QueuePause.Set(qp)
			} else if notice != "" && rb.hasPause {
				sess.QueuePause.Set(rb.pause)
			}
		}
		if notice != "" {
			sess.Notice.Set(notice)
		}
	})
}

func (sh *Shell) runChatQueueRPC(sess *chatui.SessionState, fn func(context.Context, *ipc.Client) error) {
	sh.runChatQueueRPCWithRollback(sess, chatQueueRollback{}, fn)
}

func (sh *Shell) runChatQueueRPCWithRollback(
	sess *chatui.SessionState,
	rb chatQueueRollback,
	fn func(context.Context, *ipc.Client) error,
) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	startSeq := sh.bumpChatQueueSeq(sess)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var client *ipc.Client
		var err error
		if dc := sh.wb.ade.DrainingClientForSession(sess.SessionID); dc != nil {
			client = dc
		} else {
			client, err = sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		}
		if err == nil {
			err = fn(ctx, client)
		}
		notice := ""
		if err != nil {
			notice = sh.T(i18n.KeyShellQueueActionFailed) + err.Error()
		}
		if client == nil || client.Closed() {
			sh.postChatUI(sess, func() {
				if sh.chatQueueSeq(sess) == startSeq {
					if rb.hasQueue {
						sess.Queue.Set(slices.Clone(rb.queue))
					}
					if rb.hasPause {
						sess.QueuePause.Set(rb.pause)
					}
				}
				if notice != "" {
					sess.Notice.Set(notice)
				}
			})
			return
		}
		sh.syncChatQueueAndPauseUI(ctx, client, sess, rb, notice)
	}()
}

func (sh *Shell) sendAllQueuedChatAsync(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	cachedRev := ""
	if sess.QueueRevision != nil {
		cachedRev = strings.TrimSpace(sess.QueueRevision.Peek())
	}
	busy := sess.Busy.Peek()
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		rev, err := sh.fetchQueueRevisionForRPC(ctx, client, sess.SessionID, "")
		if err != nil {
			if cachedRev == "" {
				return err
			}
			rev = cachedRev
		}
		params := map[string]any{
			"session_id":        sess.SessionID,
			"expected_revision": rev,
		}
		var snap wireSessionSnapshot
		if client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sess.SessionID}, &snap) == nil {
			if activeTurn := strings.TrimSpace(firstNonEmptyString(snap.ActiveTurnItemID, snap.State.ActiveTurnItemID)); activeTurn != "" {
				params["live_turn_item_id"] = activeTurn
				params["child_ready"] = true
			} else if busy && snap.Busy {
				params["child_ready"] = true
			}
		} else if busy {
			params["child_ready"] = true
		}
		return client.Call(ctx, rpcv1.MethodChatQueueSendAll, params, nil)
	})
}

func (sh *Shell) stopChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	settleChatSessionStreamingRows(sess, true)
	if len(sess.Queue.Peek()) > 0 {
		sess.QueuePause.Set(chatui.QueuePauseState{
			Paused: true,
			Reason: "stopped",
		})
	}
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": sess.SessionID}, nil)
		sh.syncChatQueueAndPauseUI(ctx, client, sess, chatQueueRollback{}, "")
	}()
}

func (sh *Shell) chatQueueActionAsync(sess *chatui.SessionState, method string, params map[string]any) {
	sh.chatQueueActionWithRollbackAsync(sess, method, params, chatQueueRollback{})
}

func (sh *Shell) chatQueueActionWithRollbackAsync(
	sess *chatui.SessionState,
	method string,
	params map[string]any,
	rb chatQueueRollback,
) {
	sh.runChatQueueRPCWithRollback(sess, rb, func(ctx context.Context, client *ipc.Client) error {
		return client.Call(ctx, method, params, nil)
	})
}

func (sh *Shell) chatSessionEnvID(sess *chatui.SessionState) string {
	if sess == nil {
		return coreprojects.EnvLocalID
	}
	if binding, ok := sh.chatSessionBinding(sess.SessionID); ok {
		if cleanEnv := strings.TrimSpace(binding.EnvID); cleanEnv != "" {
			return cleanEnv
		}
	}
	return coreprojects.EnvLocalID
}

func (sh *Shell) chatModelsNeedFetch(sess *chatui.SessionState, agentID string) bool {
	if sess == nil {
		return false
	}
	agent := chatui.CanonicalAgentID(agentID)
	if agent == "" {
		agent = chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
	}
	modelsAgent := chatui.CanonicalAgentID(sess.ModelsAgent.Peek())
	wantEnv := sh.chatSessionEnvID(sess)
	modelsEnv := ""
	if sess.ModelsEnvID != nil {
		modelsEnv = strings.TrimSpace(sess.ModelsEnvID.Peek())
	}
	if agent != "" && modelsAgent != agent {
		return true
	}
	if sess.ModelsEnvID != nil && modelsEnv != wantEnv {
		return true
	}
	return len(sess.Models.Peek()) == 0 && !sess.ModelsLoading.Peek()
}

func (sh *Shell) fetchChatModelsAsync(sess *chatui.SessionState, agentID string, force, ensureDaemon bool) {
	sh.fetchChatModelsAsyncWithOptions(sess, agentID, force, ensureDaemon, false)
}

func (sh *Shell) fetchChatModelsAsyncWithOptions(
	sess *chatui.SessionState,
	agentID string,
	force, ensureDaemon, silent bool,
) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	agent := chatui.CanonicalAgentID(agentID)
	if agent == "" {
		agent = chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
	}
	if !ensureDaemon && sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		return
	}
	envID := sh.chatSessionEnvID(sess)
	sh.postChatUI(sess, func() {
		curEnv := ""
		if sess.ModelsEnvID != nil {
			curEnv = strings.TrimSpace(sess.ModelsEnvID.Peek())
		}
		if sess.ModelsAgent.Peek() != agent || (sess.ModelsEnvID != nil && curEnv != envID) {
			sess.Models.Set(nil)
		}
		sess.ModelsAgent.Set(agent)
		if sess.ModelsEnvID != nil {
			sess.ModelsEnvID.Set(envID)
		}
		sess.ModelsLoading.Set(true)
		if !silent {
			sess.ModelsError.Set("")
		}
	})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		var client *ipc.Client
		var err error
		if ensureDaemon {
			if dc := sh.wb.ade.DrainingClientForSession(sess.SessionID); dc != nil {
				client = dc
			} else {
				client, err = sh.wb.ade.EnsureDaemonRunning(ctx, nil)
			}
		} else {
			client = sh.wb.ade.DaemonClientForSession(sess.SessionID)
			if client == nil {
				err = errors.New("daemon not connected")
			}
		}
		matchesScope := func() bool {
			if sess.ModelsAgent.Peek() != agent {
				return false
			}
			if sess.ModelsEnvID != nil && strings.TrimSpace(sess.ModelsEnvID.Peek()) != envID {
				return false
			}
			return true
		}
		failFetch := func(msg string) {
			sess.ClearPendingEffortStep()
			sess.ModelsLoading.Set(false)
			if silent {
				sess.ModelsAgent.Set("")
				return
			}
			sess.ModelsError.Set(msg)
		}
		if err != nil {
			sh.postChatUI(sess, func() {
				if matchesScope() {
					failFetch(sh.T(i18n.KeyShellDaemonUnavailable) + err.Error())
				}
			})
			return
		}

		params := map[string]any{
			"scope_key":  agent,
			"agent_kind": agent,
		}
		if sid := strings.TrimSpace(sess.SessionID); sid != "" {
			params["session_id"] = sid
		}
		if binding, ok := sh.chatSessionBinding(sess.SessionID); ok {
			if cleanEnv := strings.TrimSpace(binding.EnvID); cleanEnv != "" {
				params["env_id"] = cleanEnv
				if distro, ok := strings.CutPrefix(cleanEnv, "wsl:"); ok && strings.TrimSpace(distro) != "" {
					params["wsl_distro"] = strings.TrimSpace(distro)
				}
			}
			if cleanWS := strings.TrimSpace(binding.WorkspaceID); cleanWS != "" {
				params["workspace_id"] = cleanWS
			}
		}
		if force {
			params["force_refresh"] = true
		}
		var entry catalog.Entry
		callErr := client.Call(ctx, rpcv1.MethodChatModelsList, params, &entry)
		sh.postChatUI(sess, func() {
			if !matchesScope() {
				return
			}
			if callErr != nil {
				failFetch(callErr.Error())
				return
			}
			agentLbl := chatui.AgentDisplayName(agent)
			choices := modelChoicesFromCatalogEntry(agent, entry)
			sess.Models.Set(choices)
			if len(choices) == 0 {
				reason := firstNonEmptyString(entry.ErrorDetail, entry.UnavailableReason)
				if reason == "" {
					reason = sh.Tf(i18n.KeyShellNoModelsReturnedByS, agentLbl)
				}
				failFetch(reason)
				return
			}
			sess.ModelsLoading.Set(false)
			sess.ModelsError.Set("")
			if chatui.CanonicalAgentID(sh.effectiveChatAgent(sess)) != agent {
				return
			}
			_, curOpts := sh.snapshotChatSyncMeta(sess)
			curModelID := strings.TrimSpace(sess.ModelID.Peek())
			matched := findModelChoice(choices, curModelID)
			if matched == nil && !(curModelID == "" && curOpts.model > 0) {
				matched = findModelChoice(choices, entry.DefaultModel)
			}
			if matched != nil {
				sess.ModelID.Set(matched.ModelID)
				sess.ModelLabel.Set(matched.ModelLabel)
				if strings.TrimSpace(sess.Effort.Peek()) == "" && matched.DefaultEffort != "" {
					sess.Effort.Set(matched.DefaultEffort)
				}
			}
			if pending := sess.TakePendingEffortStep(); pending != 0 {
				chatui.StepReasoningEffort(sess, sh.chatActionsFor(sess, ""), pending)
			}
		})
	}()
}

func findModelChoice(choices []chatui.ModelChoice, id string) *chatui.ModelChoice {
	needle := strings.TrimSpace(id)
	if needle == "" {
		return nil
	}
	for i := range choices {
		if choices[i].ModelID == needle {
			return &choices[i]
		}
	}
	for i := range choices {
		if strings.EqualFold(choices[i].ModelID, needle) {
			return &choices[i]
		}
	}
	if fam, _, _, ok := catalog.SplitEffortSuffix(needle); ok {
		for i := range choices {
			ag := chatui.CanonicalAgentID(choices[i].AgentID)
			if ag == "agy" && strings.EqualFold(choices[i].ModelID, fam) {
				return &choices[i]
			}
		}
	}
	return nil
}

func resolveModelDisplayLabel(choices []chatui.ModelChoice, modelID, fallback string) string {
	if mc := findModelChoice(choices, modelID); mc != nil && strings.TrimSpace(mc.ModelLabel) != "" {
		return mc.ModelLabel
	}
	if lbl := strings.TrimSpace(fallback); lbl != "" {
		return lbl
	}
	return strings.TrimSpace(modelID)
}

func (sh *Shell) syncChatSessionAgentAsync(
	sess *chatui.SessionState,
	prevAgent, prevModel, prevModelLabel, prevEffort string,
	prevFast bool,
	prevPerm chatui.PermissionMode,
	prevPlanMode bool,
	targetAgent, targetModel, targetEffort string,
	targetFast bool,
) {
	if sess == nil {
		return
	}
	targetAgent = chatui.CanonicalAgentID(targetAgent)
	prevAgent = chatui.CanonicalAgentID(prevAgent)
	if sh.wb == nil || sh.wb.ade == nil || sh.wb.ade.DaemonClientForSession(sess.SessionID) == nil {
		if !isAntigravityAgent(targetAgent) {
			sh.releaseChatSwarm(sess.SessionID)
		}
		if sess.ContextUsage != nil {
			sess.ContextUsage.Set(nil)
		}
		return
	}
	_, startOpts := sh.snapshotChatSyncMeta(sess)
	permMode := string(prevPerm)
	go func() {
		client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
		if client == nil {
			if !isAntigravityAgent(targetAgent) {
				sh.releaseChatSwarm(sess.SessionID)
			}
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		params := map[string]any{
			"session_id":      sess.SessionID,
			"target_agent":    targetAgent,
			"target_model":    targetModel,
			"permission_mode": permMode,
		}
		var res map[string]any
		err := client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
				if !isAntigravityAgent(targetAgent) {
					sh.releaseChatSwarm(sess.SessionID)
				}
				return
			}
			msg := sh.T(i18n.KeyShellCouldNotSwitchAgent) + err.Error()
			if strings.Contains(err.Error(), "lacks approval support") {
				agName := chatui.AgentDisplayName(targetAgent)
				msg = sh.Tf(i18n.KeyShellCannotSwitchAnAskMode, agName, agName)
			}
			sh.postChatUI(sess, func() {
				_, curOpts := sh.snapshotChatSyncMeta(sess)
				if curOpts.agent != startOpts.agent {
					return
				}
				if prevAgent != "" && strings.EqualFold(strings.TrimSpace(sess.AgentID.Peek()), targetAgent) {
					sh.bumpChatLocalOptGen(sess, "agent", "model", "effort", "fast", "perm", "plan_mode")
					sess.AgentID.Set(prevAgent)
					sess.AgentLabel.Set(chatui.AgentDisplayName(prevAgent))
					sess.ModelID.Set(prevModel)
					sess.ModelLabel.Set(firstNonEmptyString(prevModelLabel, "Default"))
					sess.Effort.Set(prevEffort)
					sess.FastMode.Set(prevFast)
					sess.PermissionMode.Set(prevPerm)
					sess.PlanMode.Set(prevPlanMode)
					sh.syncOpenChatsToSidebar()
					sh.fetchChatModelsAsync(sess, prevAgent, false, false)
				}
				sess.Notice.Set(msg)
			})
			return
		}
		if !isAntigravityAgent(targetAgent) {
			sh.releaseChatSwarm(sess.SessionID)
		}
		sh.postChatUI(sess, func() {
			_, curOpts := sh.snapshotChatSyncMeta(sess)
			if curOpts.agent == startOpts.agent && sess.ContextUsage != nil {
				sess.ContextUsage.Set(nil)
			}
		})
		if effRaw, ok := res["effective_mode"].(string); ok {
			if effPerm, valid := parsePermissionModeValue(effRaw); valid {
				sh.postChatUI(sess, func() {
					_, curOpts := sh.snapshotChatSyncMeta(sess)
					if curOpts.agent == startOpts.agent && curOpts.perm == startOpts.perm {
						sess.PermissionMode.Set(effPerm)
					}
				})
			}
		}
		_, curOpts := sh.snapshotChatSyncMeta(sess)
		if curOpts.agent != startOpts.agent {
			return
		}
		if isAntigravityAgent(targetAgent) {
			sh.ensureSwarmWatchAsync(sess.SessionID)
		}
		updateParams := map[string]any{"session_id": sess.SessionID}
		if curOpts.model == startOpts.model {
			updateParams["model"] = targetModel
		}
		if curOpts.effort == startOpts.effort {
			updateParams["effort"] = targetEffort
		}
		if curOpts.fast == startOpts.fast {
			updateParams["fast"] = targetFast
		}
		if curOpts.planMode == startOpts.planMode && !chatAgentSupportsPlanMode(targetAgent) {
			updateParams["plan_mode"] = false
		}
		if len(updateParams) > 1 {
			_ = client.Call(ctx, rpcv1.MethodChatSessionUpdate, updateParams, nil)
		}
		if binding, ok := sh.chatSessionBinding(sess.SessionID); ok && binding.WorkspaceID != "" {
			sh.scheduleProjectsCatalogRefresh()
		}
	}()
}

func (sh *Shell) loadChatToolFullOutputAsync(
	sess *chatui.SessionState,
	itemID string,
	done func(fullOutput string, err error),
) {
	if done == nil {
		return
	}
	if sh == nil || sh.wb == nil || sh.wb.ade == nil || sess == nil ||
		strings.TrimSpace(sess.SessionID) == "" || strings.TrimSpace(itemID) == "" {
		done("", fmt.Errorf("chat tool output unavailable"))
		return
	}
	client := sh.wb.ade.DaemonClientForSession(sess.SessionID)
	if client == nil {
		done("", fmt.Errorf("daemon unavailable"))
		return
	}
	sessID := sess.SessionID
	cleanItemID := strings.TrimSpace(itemID)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		var res struct {
			Output string `json:"output"`
			Found  bool   `json:"found"`
		}
		err := client.Call(ctx, rpcv1.MethodChatItemOutput, map[string]any{
			"session_id": sessID,
			"item_id":    cleanItemID,
		}, &res)
		sh.postChatUI(sess, func() {
			if err != nil {
				done("", err)
				return
			}
			if !res.Found || res.Output == "" {
				done("", fmt.Errorf("full tool output not found"))
				return
			}
			done(res.Output, nil)
		})
	}()
}
