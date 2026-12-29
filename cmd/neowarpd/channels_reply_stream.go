package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	channelChatStreamTimeout        = 15 * time.Minute
	channelChatFlushInterval        = 500 * time.Millisecond
	defaultChannelHeartbeatInterval = 8 * time.Second
	defaultChannelStallThreshold    = 60 * time.Second
	channelPendingReplyRetryPeriod  = 15 * time.Second
	channelPendingReplyTTL          = 10 * time.Minute
	maxPendingChannelReplies        = 64
	methodChannelReplyForward       = "channel.reply.forward"
)

type channelReplyForwardParams struct {
	ChannelID string                    `json:"channel_id"`
	Reply     channelv1.ChatReplyParams `json:"reply"`
}

type channelReplyUpdate struct {
	text    string
	done    bool
	isError bool
	err     string
	force   bool
}

type channelReplyStreamerOptions struct {
	interactive       bool
	heartbeatInterval time.Duration
	stallThreshold    time.Duration
	streamTimeout     time.Duration
	flushInterval     time.Duration
	rt                *channelsRuntime
	now               func() time.Time
}

type pendingChannelReply struct {
	channelID string
	reply     channelv1.ChatReplyParams
	enqueued  time.Time
}

type streamerLiveSnapshot struct {
	activeStep     string
	startedAt      time.Time
	lastEventAt    time.Time
	queued         bool
	pendingPrompts int
	stalled        bool
	stalledSec     int64
}

type channelReplyStreamer struct {
	d                 *Daemon
	rt                *channelsRuntime
	parentCtx         context.Context
	host              *channels.PluginHost
	svc               *chat.Service
	sessionID         string
	subID             string
	replyID           string
	channelID         string
	threadID          string
	prefix            string
	interactive       bool
	heartbeatInterval time.Duration
	stallThreshold    time.Duration
	streamTimeout     time.Duration
	flushInterval     time.Duration
	now               func() time.Time

	mu             sync.Mutex
	itemOrder      []string
	itemTexts      map[string]string
	seenUserMsgIDs map[string]struct{}
	accepted       bool
	queued         bool
	queuePos       int
	waitUserMsgID  string
	seenRun        bool
	activeTool     string
	compacting     bool
	pendingPrompts int
	turnOutcome    string
	failureReason  string
	startedAt      time.Time
	lastEventAt    time.Time
	closed         bool
	releaseHold    func()
	updates        chan channelReplyUpdate
	abortCh        chan string
	abortOnce      sync.Once
}

func (d *Daemon) channelReplyParentCtx() context.Context {
	if d != nil {
		d.handoffMu.Lock()
		ctx := d.serveCtx
		d.handoffMu.Unlock()
		if ctx != nil {
			return ctx
		}
	}
	return context.Background()
}

func (d *Daemon) holdHandoffInflight() func() {
	if d == nil {
		return func() {}
	}
	d.handoffMu.Lock()
	d.handoffInflight++
	d.handoffMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			d.handoffMu.Lock()
			if d.handoffInflight > 0 {
				d.handoffInflight--
			}
			d.handoffMu.Unlock()
		})
	}
}

func newChannelReplyStreamer(
	d *Daemon,
	host *channels.PluginHost,
	svc *chat.Service,
	sessionID, subID, replyID, channelID, threadID, prefix string,
) *channelReplyStreamer {
	return newChannelReplyStreamerWithOptions(
		d, host, svc, sessionID, subID, replyID, channelID, threadID, prefix,
		channelReplyStreamerOptions{},
	)
}

func newChannelReplyStreamerWithOptions(
	d *Daemon,
	host *channels.PluginHost,
	svc *chat.Service,
	sessionID, subID, replyID, channelID, threadID, prefix string,
	opts channelReplyStreamerOptions,
) *channelReplyStreamer {
	nowFn := opts.now
	if nowFn == nil {
		nowFn = time.Now
	}
	hb := opts.heartbeatInterval
	if hb <= 0 {
		hb = defaultChannelHeartbeatInterval
	}
	stall := opts.stallThreshold
	if stall <= 0 {
		stall = defaultChannelStallThreshold
	}
	timeout := opts.streamTimeout
	if timeout <= 0 {
		timeout = channelChatStreamTimeout
	}
	flush := opts.flushInterval
	if flush <= 0 {
		flush = channelChatFlushInterval
	}
	rt := opts.rt
	if rt == nil && d != nil {
		rt = d.currentChannelsRuntime()
	}
	now := nowFn()
	return &channelReplyStreamer{
		d:                 d,
		rt:                rt,
		parentCtx:         d.channelReplyParentCtx(),
		host:              host,
		svc:               svc,
		sessionID:         sessionID,
		subID:             subID,
		replyID:           replyID,
		channelID:         channelID,
		threadID:          threadID,
		prefix:            prefix,
		interactive:       opts.interactive,
		heartbeatInterval: hb,
		stallThreshold:    stall,
		streamTimeout:     timeout,
		flushInterval:     flush,
		now:               nowFn,
		itemTexts:         make(map[string]string),
		seenUserMsgIDs:    make(map[string]struct{}),
		startedAt:         now,
		lastEventAt:       now,
		updates:           make(chan channelReplyUpdate, 1),
		abortCh:           make(chan string, 1),
	}
}

func (s *channelReplyStreamer) Start() {
	if s.rt != nil {
		s.rt.registerActiveStreamer(s)
	}
	s.svc.SubscribeWire(s.sessionID, s.subID, s.onWireEvent)
	go s.run()
}

// SetSubmission notifies an interactive streamer once svc.Send succeeds.
func (s *channelReplyStreamer) SetSubmission(userMsgID string, queued bool, queuePos int) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := s.now()
	s.accepted = true
	s.startedAt = now
	s.lastEventAt = now
	cleanID := strings.TrimSpace(userMsgID)
	if queued && cleanID != "" {
		if _, alreadySeen := s.seenUserMsgIDs[cleanID]; !alreadySeen {
			s.queued = true
			s.queuePos = queuePos
			s.waitUserMsgID = cleanID
		}
	}
	upd := channelReplyUpdate{text: s.buildCombinedTextLocked(), force: s.interactive}
	s.mu.Unlock()
	s.pushUpdate(upd)
}

func (s *channelReplyStreamer) isWaitingInQueue() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.closed && s.queued && s.waitUserMsgID != ""
}

func (s *channelReplyStreamer) liveSnapshot(now time.Time) streamerLiveSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := streamerLiveSnapshot{
		startedAt:      s.startedAt,
		lastEventAt:    s.lastEventAt,
		queued:         s.queued,
		pendingPrompts: s.pendingPrompts,
	}
	switch {
	case s.queued:
		snap.activeStep = "queued"
	case s.pendingPrompts > 0:
		snap.activeStep = "waiting_approval"
	case s.compacting:
		snap.activeStep = "compacting"
	case s.activeTool != "":
		snap.activeStep = s.activeTool
	case len(s.itemOrder) > 0:
		snap.activeStep = "streaming"
	default:
		snap.activeStep = "thinking"
	}
	if !s.queued && s.pendingPrompts == 0 && !s.lastEventAt.IsZero() {
		silent := now.Sub(s.lastEventAt)
		if silent >= s.stallThreshold {
			snap.stalled = true
			snap.stalledSec = int64(silent.Seconds())
		}
	}
	return snap
}

func (s *channelReplyStreamer) acquireFinalDeliveryHoldLocked() {
	if s.releaseHold == nil && s.d != nil {
		s.releaseHold = s.d.holdHandoffInflight()
	}
}

func (s *channelReplyStreamer) releaseFinalDeliveryHold() {
	s.mu.Lock()
	rel := s.releaseHold
	s.releaseHold = nil
	s.mu.Unlock()
	if rel != nil {
		rel()
	}
}

func (s *channelReplyStreamer) Abort(errMsg string) {
	s.abortOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		if errMsg != "" {
			s.acquireFinalDeliveryHoldLocked()
		}
		s.mu.Unlock()
		select {
		case s.abortCh <- errMsg:
		default:
		}
	})
}

func (s *channelReplyStreamer) pushUpdate(upd channelReplyUpdate) {
	select {
	case prev := <-s.updates:
		if prev.done && !upd.done {
			s.updates <- prev
			return
		}
	default:
	}
	s.updates <- upd
}

func (s *channelReplyStreamer) onWireEvent(ev chatjournal.WireEvent) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	now := s.now()

	if !s.accepted {
		for _, it := range ev.Items {
			if it.Kind == chatjournal.ItemKindMessage && strings.EqualFold(it.Role, "user") && it.ItemID != "" {
				s.seenUserMsgIDs[it.ItemID] = struct{}{}
			}
		}
	}

	if s.waitUserMsgID != "" {
		matched := false
		for _, it := range ev.Items {
			if it.Kind == chatjournal.ItemKindMessage &&
				strings.EqualFold(it.Role, "user") &&
				it.ItemID == s.waitUserMsgID {
				matched = true
				break
			}
		}
		if !matched {
			if ev.Type == chatjournal.WireEventEnd {
				s.closed = true
				s.acquireFinalDeliveryHoldLocked()
				s.pushUpdate(channelReplyUpdate{
					done:    true,
					isError: true,
					err:     "会话已关闭，排队中的消息未执行",
				})
				return false
			}
			return true
		}
		s.queued = false
		s.queuePos = 0
		s.waitUserMsgID = ""
		s.seenRun = true
		s.startedAt = now
		s.lastEventAt = now
		s.pushUpdate(channelReplyUpdate{text: s.buildCombinedTextLocked(), force: s.interactive})
		return true
	}

	statusChanged := false
	textChanged := false
	if ev.TurnRunning {
		if !s.seenRun {
			statusChanged = true
		}
		s.seenRun = true
		s.lastEventAt = now
	}
	if ev.Compacting != nil && *ev.Compacting != s.compacting {
		s.compacting = *ev.Compacting
		s.lastEventAt = now
		statusChanged = true
	}
	if ev.PendingPrompts != s.pendingPrompts {
		s.pendingPrompts = ev.PendingPrompts
		s.lastEventAt = now
		statusChanged = true
	}
	if strings.EqualFold(strings.TrimSpace(ev.NoticeLevel), "error") && strings.TrimSpace(ev.NoticeText) != "" {
		s.failureReason = strings.TrimSpace(ev.NoticeText)
		s.lastEventAt = now
	}

	for _, it := range ev.Items {
		s.lastEventAt = now
		switch it.Kind {
		case chatjournal.ItemKindMessage:
			if !strings.EqualFold(it.Role, "assistant") || it.ItemID == "" {
				continue
			}
			cur, exists := s.itemTexts[it.ItemID]
			if !exists {
				s.itemOrder = append(s.itemOrder, it.ItemID)
			}
			if it.TextAppend != nil {
				if it.TextAppend.From >= 0 && it.TextAppend.From <= len(cur) {
					cur = cur[:it.TextAppend.From] + it.TextAppend.Text
				} else {
					cur += it.TextAppend.Text
				}
				s.itemTexts[it.ItemID] = cur
				textChanged = true
			} else if it.Text != "" {
				s.itemTexts[it.ItemID] = it.Text
				textChanged = true
			}
			if textChanged && s.activeTool != "" {
				s.activeTool = ""
				statusChanged = true
			}

		case chatjournal.ItemKindToolCall:
			lc := strings.ToLower(strings.TrimSpace(it.LifecycleState))
			if lc == "" || lc == "running" {
				label := formatChannelToolLabel(it)
				if label != s.activeTool {
					s.activeTool = label
					statusChanged = true
				}
			} else if s.activeTool != "" {
				s.activeTool = ""
				statusChanged = true
			}

		case chatjournal.ItemKindStatus:
			lc := strings.ToLower(strings.TrimSpace(it.LifecycleState))
			if lc == "failed" || it.IsError {
				if txt := strings.TrimSpace(it.Text); txt != "" {
					s.failureReason = txt
				}
			}

		case chatjournal.ItemKindTurn:
			lc := strings.ToLower(strings.TrimSpace(it.LifecycleState))
			switch lc {
			case "running":
				if !s.seenRun {
					statusChanged = true
				}
				s.seenRun = true
			case "completed", "failed", "cancelled", "interrupted":
				s.turnOutcome = lc
			}
		}
	}

	done := ev.Type == chatjournal.WireEventEnd || s.turnOutcome != "" || (s.seenRun && !ev.TurnRunning)
	if !textChanged && !statusChanged && !done {
		return true
	}

	body := s.buildCombinedTextLocked()
	upd := channelReplyUpdate{
		text:  body,
		done:  done,
		force: statusChanged && s.interactive,
	}
	if done {
		s.closed = true
		isErr, errMsg := s.classifyTerminalLocked(ev.Type == chatjournal.WireEventEnd, body)
		upd.isError = isErr
		upd.err = errMsg
		if body != "" || isErr || s.interactive {
			s.acquireFinalDeliveryHoldLocked()
		}
	}
	s.pushUpdate(upd)
	return !done
}

func (s *channelReplyStreamer) classifyTerminalLocked(wireEnded bool, body string) (bool, string) {
	switch s.turnOutcome {
	case "failed":
		return true, firstNonEmptyStr(s.failureReason, "执行失败，未返回有效结果")
	case "cancelled":
		return true, firstNonEmptyStr(s.failureReason, "执行已取消或被中止")
	case "interrupted":
		return true, firstNonEmptyStr(s.failureReason, "执行已中断")
	case "completed":
		return false, ""
	}
	if s.failureReason != "" {
		return true, s.failureReason
	}
	if wireEnded && body == "" && s.interactive {
		return true, "会话连接已结束，未收到完整回复"
	}
	if s.seenRun && body == "" && s.interactive {
		return true, "执行已中断（未生成回复内容）"
	}
	return false, ""
}

func (s *channelReplyStreamer) buildCombinedTextLocked() string {
	var parts []string
	for _, id := range s.itemOrder {
		if txt := strings.TrimSpace(s.itemTexts[id]); txt != "" {
			parts = append(parts, txt)
		}
	}
	body := strings.Join(parts, "\n\n")
	if body != "" && strings.TrimSpace(s.prefix) != "" {
		return s.prefix + body
	}
	return body
}

func (s *channelReplyStreamer) renderLiveCardText(body string, now time.Time) string {
	if !s.interactive {
		return body
	}
	s.mu.Lock()
	queued := s.queued
	queuePos := s.queuePos
	pendingPrompts := s.pendingPrompts
	compacting := s.compacting
	activeTool := s.activeTool
	seenRun := s.seenRun
	startedAt := s.startedAt
	lastEventAt := s.lastEventAt
	s.mu.Unlock()

	elapsed := max(int64(now.Sub(startedAt).Seconds()), 0)
	silentDur := max(now.Sub(lastEventAt), 0)
	silentSec := max(int64(silentDur.Seconds()), 1)
	hbClock := now.Format("15:04:05")
	elapsedText := formatDurationCompact(elapsed)

	var statusLine string
	switch {
	case queued:
		if queuePos > 0 {
			statusLine = fmt.Sprintf("📥 当前有任务运行中，已排入队列（第 %d 位）· 等待 %s · 心跳 %s", queuePos, elapsedText, hbClock)
		} else {
			statusLine = fmt.Sprintf("📥 当前有任务运行中，已排入队列 · 等待 %s · 心跳 %s", elapsedText, hbClock)
		}
	case pendingPrompts > 0:
		statusLine = fmt.Sprintf("⏸ 等待审批（%d 项待确认）· 已运行 %s · 心跳 %s", pendingPrompts, elapsedText, hbClock)
	case s.stallThreshold > 0 && silentDur >= s.stallThreshold:
		statusLine = fmt.Sprintf(
			"⚠️ 已 %s 无新进展（可能模型排队或网络卡顿，可发送 /stop 中止）· 总耗时 %s · 心跳 %s",
			formatDurationCompact(silentSec), elapsedText, hbClock,
		)
	case compacting:
		statusLine = fmt.Sprintf("🗜 正在整理上下文 · 已运行 %s · 心跳 %s", elapsedText, hbClock)
	case activeTool != "":
		statusLine = fmt.Sprintf("🔧 正在执行：%s · 已运行 %s · 心跳 %s", activeTool, elapsedText, hbClock)
	case body != "":
		statusLine = fmt.Sprintf("🔄 正在生成回复 · 已运行 %s · 心跳 %s", elapsedText, hbClock)
	case !seenRun:
		statusLine = fmt.Sprintf("⏳ 已收到消息，正在启动 · %s · 心跳 %s", elapsedText, hbClock)
	default:
		statusLine = fmt.Sprintf("🔄 思考中 · 已运行 %s · 心跳 %s", elapsedText, hbClock)
	}

	if strings.TrimSpace(body) == "" {
		return statusLine
	}
	return body + "\n\n---\n_" + statusLine + "_"
}

func (s *channelReplyStreamer) run() {
	defer func() {
		if s.svc != nil {
			s.svc.UnsubscribeWire(s.sessionID, s.subID)
		}
		if s.rt != nil {
			s.rt.unregisterActiveStreamer(s.replyID)
		}
		s.releaseFinalDeliveryHold()
	}()

	ctx, cancel := context.WithTimeout(s.parentCtx, s.streamTimeout)
	defer cancel()
	flushTicker := time.NewTicker(s.flushInterval)
	defer flushTicker.Stop()
	hbTicker := time.NewTicker(s.heartbeatInterval)
	defer hbTicker.Stop()

	var (
		extRef   json.RawMessage
		started  bool
		lastSent string
		latest   string
		dirty    bool
	)

	persistActiveRef := func(ref json.RawMessage) {
		if !s.interactive || len(ref) == 0 || s.rt == nil || s.rt.store == nil {
			return
		}
		s.mu.Lock()
		startedAt := s.startedAt
		s.mu.Unlock()
		saveCtx, saveCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer saveCancel()
		_ = s.rt.store.SaveActiveReply(saveCtx, s.channelID, s.threadID, &channels.ActiveReplyMeta{
			ReplyID:     s.replyID,
			SessionID:   s.sessionID,
			ExternalRef: ref,
			OwnerPID:    os.Getpid(),
			StartedAt:   startedAt.UTC().Format(time.RFC3339),
		})
	}

	clearActiveRef := func() {
		if !s.interactive || s.rt == nil || s.rt.store == nil {
			return
		}
		clrCtx, clrCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer clrCancel()
		_ = s.rt.store.ClearActiveReplyIfMatch(clrCtx, s.channelID, s.threadID, s.replyID)
	}

	deliverOnce := func(reply channelv1.ChatReplyParams) (channelv1.ChatReplyResult, error) {
		localAllowed := s.host != nil && (s.d == nil || !s.d.handoffDraining.Load())
		var (
			res channelv1.ChatReplyResult
			err error
		)
		if localAllowed {
			callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
			res, err = s.host.ReplyChat(callCtx, s.channelID, reply)
			callCancel()
		}
		if (!localAllowed || err != nil) && s.d != nil && (s.d.handoffDraining.Load() || !localAllowed) {
			res, err = s.d.forwardChannelReplyToPrimary(s.channelID, reply)
		}
		if err == nil && len(res.ExternalRef) > 0 {
			extRef = res.ExternalRef
		}
		return res, err
	}

	sendReply := func(phase channelv1.ChatReplyPhase, text, errMsg string) error {
		if strings.TrimSpace(s.threadID) == "" {
			return nil
		}
		isTerminal := phase == channelv1.ChatReplyFinish || phase == channelv1.ChatReplyError
		reply := channelv1.ChatReplyParams{
			ReplyID:          s.replyID,
			ExternalThreadID: s.threadID,
			ExternalRef:      extRef,
			Phase:            phase,
			Text:             text,
			Error:            errMsg,
		}
		if !isTerminal {
			_, err := deliverOnce(reply)
			if err == nil && len(extRef) > 0 {
				persistActiveRef(extRef)
			}
			return err
		}

		backoffs := []time.Duration{400 * time.Millisecond, 1000 * time.Millisecond, 2000 * time.Millisecond}
		var lastErr error
		for attempt := 0; attempt <= len(backoffs); attempt++ {
			reply.ExternalRef = extRef
			_, err := deliverOnce(reply)
			if err == nil {
				clearActiveRef()
				return nil
			}
			lastErr = err
			if attempt < len(backoffs) {
				time.Sleep(backoffs[attempt])
			}
		}
		if s.rt != nil {
			reply.ExternalRef = extRef
			s.rt.enqueuePendingReply(s.channelID, reply)
		}
		return lastErr
	}

	pushLive := func(force bool) {
		if !s.interactive && latest == "" {
			return
		}
		rendered := s.renderLiveCardText(latest, s.now())
		if rendered == "" || (!force && rendered == lastSent) {
			return
		}
		phase := channelv1.ChatReplyDelta
		if !started {
			phase = channelv1.ChatReplyStart
		}
		if err := sendReply(phase, rendered, ""); err == nil {
			started = true
			lastSent = rendered
			dirty = false
		}
	}

	for {
		select {
		case errMsg := <-s.abortCh:
			if errMsg != "" {
				_ = sendReply(channelv1.ChatReplyError, latest, errMsg)
			} else if started {
				clearActiveRef()
			}
			return

		case <-ctx.Done():
			if s.parentCtx.Err() != nil {
				if started {
					_ = sendReply(channelv1.ChatReplyError, latest, "NeoWarp 服务正在关闭，本次执行已中断")
				}
				return
			}
			if started || s.interactive {
				timeoutMsg := fmt.Sprintf("执行超时（已达 %s 上限），请发送 /status 检查会话状态", formatDurationCompact(int64(s.streamTimeout.Seconds())))
				_ = sendReply(channelv1.ChatReplyError, latest, timeoutMsg)
			}
			return

		case upd := <-s.updates:
			latest = upd.text
			dirty = true
			if upd.done {
				if upd.isError {
					if started || s.interactive || latest != "" {
						_ = sendReply(channelv1.ChatReplyError, latest, upd.err)
					}
					return
				}
				if latest != "" {
					_ = sendReply(channelv1.ChatReplyFinish, latest, "")
				} else if started {
					_ = sendReply(channelv1.ChatReplyFinish, "（执行已完成，无文本输出）", "")
				}
				return
			}
			if upd.force || (!started && latest != "") {
				pushLive(upd.force)
			}

		case <-flushTicker.C:
			if dirty {
				pushLive(false)
			}

		case <-hbTicker.C:
			if !s.interactive {
				continue
			}
			s.mu.Lock()
			ready := s.accepted
			s.mu.Unlock()
			if ready {
				pushLive(true)
			}
		}
	}
}

func (d *Daemon) forwardChannelReplyToPrimary(
	channelID string,
	reply channelv1.ChatReplyParams,
) (channelv1.ChatReplyResult, error) {
	if d == nil {
		return channelv1.ChatReplyResult{}, errors.New("daemon unavailable")
	}
	ep := d.channelRelayEP
	customEP := strings.TrimSpace(ep.Address) != ""
	if !customEP {
		var err error
		ep, err = ipc.DefaultEndpoint(d.cfg.DataDir)
		if err != nil {
			return channelv1.ChatReplyResult{}, err
		}
	}
	budget := 2500 * time.Millisecond
	if reply.Phase == channelv1.ChatReplyFinish || reply.Phase == channelv1.ChatReplyError {
		budget = 12 * time.Second
	}
	deadline := time.Now().Add(budget)
	backoff := 150 * time.Millisecond
	var lastErr error
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if lastErr == nil {
				lastErr = context.DeadlineExceeded
			}
			return channelv1.ChatReplyResult{}, lastErr
		}
		attemptTimeout := min(remaining, 3*time.Second)
		callCtx, cancel := context.WithTimeout(context.Background(), attemptTimeout)
		cli, err := ipc.Dial(callCtx, ep, ipc.ClientConfig{})
		if err == nil {
			hello, herr := cli.Hello(callCtx, "neowarpd-channel-relay", effectiveDaemonVersion())
			if herr != nil {
				err = herr
			} else if !customEP && hello.PID == os.Getpid() {
				err = errDraining
			} else {
				var res channelv1.ChatReplyResult
				err = cli.Call(callCtx, methodChannelReplyForward, channelReplyForwardParams{
					ChannelID: channelID,
					Reply:     reply,
				}, &res)
				_ = cli.Close()
				cancel()
				if err == nil {
					return res, nil
				}
				lastErr = err
				goto waitRetry
			}
			_ = cli.Close()
		}
		cancel()
		lastErr = err
	waitRetry:
		sleepDur := min(backoff, time.Until(deadline))
		if sleepDur <= 0 {
			return channelv1.ChatReplyResult{}, lastErr
		}
		time.Sleep(sleepDur)
		if backoff < 500*time.Millisecond {
			backoff = min(backoff*2, 500*time.Millisecond)
		}
	}
}

func (rt *channelsRuntime) registerActiveStreamer(s *channelReplyStreamer) {
	if rt == nil || s == nil {
		return
	}
	rt.activeStreamersMu.Lock()
	if rt.activeStreamers == nil {
		rt.activeStreamers = make(map[string]*channelReplyStreamer)
	}
	rt.activeStreamers[s.replyID] = s
	rt.activeStreamersMu.Unlock()
}

func (rt *channelsRuntime) unregisterActiveStreamer(replyID string) {
	if rt == nil || replyID == "" {
		return
	}
	rt.activeStreamersMu.Lock()
	delete(rt.activeStreamers, replyID)
	rt.activeStreamersMu.Unlock()
}

func (rt *channelsRuntime) hasActiveStreamer(replyID string) bool {
	if rt == nil || replyID == "" {
		return false
	}
	rt.activeStreamersMu.Lock()
	_, ok := rt.activeStreamers[replyID]
	rt.activeStreamersMu.Unlock()
	return ok
}

func (rt *channelsRuntime) activeStreamerForSession(sessionID string) *channelReplyStreamer {
	if rt == nil || strings.TrimSpace(sessionID) == "" {
		return nil
	}
	rt.activeStreamersMu.Lock()
	defer rt.activeStreamersMu.Unlock()
	var fallback *channelReplyStreamer
	for _, s := range rt.activeStreamers {
		if s.sessionID != sessionID {
			continue
		}
		if !s.isWaitingInQueue() {
			return s
		}
		if fallback == nil {
			fallback = s
		}
	}
	return fallback
}

func (rt *channelsRuntime) abortAllActiveStreamers(errMsg string) {
	if rt == nil {
		return
	}
	rt.activeStreamersMu.Lock()
	list := make([]*channelReplyStreamer, 0, len(rt.activeStreamers))
	for _, s := range rt.activeStreamers {
		list = append(list, s)
	}
	rt.activeStreamersMu.Unlock()
	for _, s := range list {
		s.Abort(errMsg)
	}
}

func (rt *channelsRuntime) abortQueuedStreamersForSession(sessionID, errMsg string) int {
	if rt == nil || strings.TrimSpace(sessionID) == "" {
		return 0
	}
	rt.activeStreamersMu.Lock()
	var targets []*channelReplyStreamer
	for _, s := range rt.activeStreamers {
		if s.sessionID == sessionID && s.isWaitingInQueue() {
			targets = append(targets, s)
		}
	}
	rt.activeStreamersMu.Unlock()
	for _, s := range targets {
		s.Abort(errMsg)
	}
	return len(targets)
}

func (rt *channelsRuntime) enqueuePendingReply(channelID string, reply channelv1.ChatReplyParams) {
	if rt == nil || strings.TrimSpace(reply.ExternalThreadID) == "" {
		return
	}
	key := strings.TrimSpace(reply.ReplyID)
	if key == "" {
		key = newChannelShortID("pend")
	}
	rt.pendingRepliesMu.Lock()
	defer rt.pendingRepliesMu.Unlock()
	if rt.pendingReplies == nil {
		rt.pendingReplies = make(map[string]pendingChannelReply)
	}
	if len(rt.pendingReplies) >= maxPendingChannelReplies {
		var oldestKey string
		var oldestAt time.Time
		for k, v := range rt.pendingReplies {
			if oldestKey == "" || v.enqueued.Before(oldestAt) {
				oldestKey = k
				oldestAt = v.enqueued
			}
		}
		if oldestKey != "" {
			delete(rt.pendingReplies, oldestKey)
		}
	}
	rt.pendingReplies[key] = pendingChannelReply{
		channelID: strings.ToLower(strings.TrimSpace(channelID)),
		reply:     reply,
		enqueued:  time.Now(),
	}
}

func (d *Daemon) flushPendingChannelReplies(rt *channelsRuntime, channelID string) {
	if d == nil || rt == nil || rt.host == nil || d.draining.Load() || d.handoffDraining.Load() {
		return
	}
	wantCh := strings.ToLower(strings.TrimSpace(channelID))
	now := time.Now()
	rt.pendingRepliesMu.Lock()
	type item struct {
		key string
		val pendingChannelReply
	}
	var batch []item
	for k, v := range rt.pendingReplies {
		if now.Sub(v.enqueued) > channelPendingReplyTTL {
			delete(rt.pendingReplies, k)
			continue
		}
		if wantCh != "" && v.channelID != wantCh {
			continue
		}
		batch = append(batch, item{key: k, val: v})
	}
	rt.pendingRepliesMu.Unlock()

	for _, it := range batch {
		callCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_, err := rt.host.ReplyChat(callCtx, it.val.channelID, it.val.reply)
		cancel()
		if err != nil {
			continue
		}
		rt.pendingRepliesMu.Lock()
		delete(rt.pendingReplies, it.key)
		rt.pendingRepliesMu.Unlock()
		if rt.store != nil {
			clrCtx, clrCancel := context.WithTimeout(context.Background(), 2*time.Second)
			_ = rt.store.ClearActiveReplyIfMatch(clrCtx, it.val.channelID, it.val.reply.ExternalThreadID, it.val.reply.ReplyID)
			clrCancel()
		}
	}
}

func (d *Daemon) reconcileOrphanedChannelReplies(rt *channelsRuntime, channelID string) {
	if d == nil || rt == nil || rt.host == nil || rt.store == nil || d.draining.Load() || d.handoffDraining.Load() {
		return
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	if cid == "" {
		return
	}
	rt.reconcileMu.Lock()
	if rt.reconciling == nil {
		rt.reconciling = make(map[string]bool)
	}
	if rt.reconciling[cid] {
		rt.reconcileMu.Unlock()
		return
	}
	rt.reconciling[cid] = true
	rt.reconcileMu.Unlock()
	defer func() {
		rt.reconcileMu.Lock()
		delete(rt.reconciling, cid)
		rt.reconcileMu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(rt.lifeCtx, 15*time.Second)
	defer cancel()
	bindings, err := rt.store.ListChatBindings(ctx, cid)
	if err != nil || len(bindings) == 0 {
		return
	}

	aliveFn := rt.isProcessAlive
	if aliveFn == nil {
		aliveFn = procutil.IsProcessAlive
	}
	chatSvc, _ := d.ensureChatService(ctx)
	selfPID := os.Getpid()

	for _, b := range bindings {
		active := channels.ParseActiveReplyMeta(b.Metadata)
		if active == nil {
			continue
		}
		if rt.hasActiveStreamer(active.ReplyID) {
			continue
		}
		if active.OwnerPID > 0 && active.OwnerPID != selfPID && aliveFn(active.OwnerPID) {
			continue
		}
		if chatSvc != nil && active.SessionID != "" && chatSvc.IsSessionLiveRunning(active.SessionID) {
			continue
		}

		reply := channelv1.ChatReplyParams{
			ReplyID:          active.ReplyID,
			ExternalThreadID: b.ExternalThreadID,
			ExternalRef:      active.ExternalRef,
			Phase:            channelv1.ChatReplyError,
			Error:            "NeoWarp 服务已重启或异常中断，本次执行未完成（可重新发送消息或发送 /status 查看状态）",
		}
		callCtx, callCancel := context.WithTimeout(ctx, 10*time.Second)
		_, rerr := rt.host.ReplyChat(callCtx, cid, reply)
		callCancel()
		if rerr != nil {
			if d.logger != nil {
				d.logger.Warn("reconcile orphaned channel reply failed",
					"channel", cid, "thread", b.ExternalThreadID, "reply_id", active.ReplyID, "err", rerr)
			}
			continue
		}
		_ = rt.store.ClearActiveReplyIfMatch(ctx, cid, b.ExternalThreadID, active.ReplyID)
	}
}

func (d *Daemon) onChannelConnected(rt *channelsRuntime, channelID string) {
	d.flushPendingChannelReplies(rt, channelID)
	d.reconcileOrphanedChannelReplies(rt, channelID)
}

func (d *Daemon) runPendingReplyRetryLoop(rt *channelsRuntime) {
	if rt == nil || rt.lifeCtx == nil {
		return
	}
	ticker := time.NewTicker(channelPendingReplyRetryPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-rt.lifeCtx.Done():
			return
		case <-ticker.C:
			d.flushPendingChannelReplies(rt, "")
		}
	}
}

func (b *daemonChannelChatBridge) SessionStatus(ctx context.Context, sessionID string) (channels.SessionRunStatus, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return channels.SessionRunStatus{}, errors.New("session_id is required")
	}
	svc, err := b.d.ensureChatService(ctx)
	if err != nil {
		return channels.SessionRunStatus{}, err
	}
	out := channels.SessionRunStatus{
		SessionID: sid,
		Running:   svc.IsSessionLiveRunning(sid),
	}
	if st, serr := svc.GetState(ctx, sid); serr == nil {
		if strings.TrimSpace(st.ActiveTurnItemID) != "" {
			out.Running = true
		}
		if ts := chatjournal.ParseTime(st.LastActivityAt); !ts.IsZero() {
			out.LastActivityAt = ts
		}
	}
	if q, qerr := svc.ListQueue(ctx, sid, ""); qerr == nil {
		out.QueueCount = len(q.Cards)
	}
	if prompts, perr := svc.ListPrompts(ctx, sid); perr == nil {
		out.PendingPrompts = len(prompts)
	}
	if rt := b.d.currentChannelsRuntime(); rt != nil {
		if active := rt.activeStreamerForSession(sid); active != nil {
			now := time.Now()
			snap := active.liveSnapshot(now)
			if !snap.queued {
				out.Running = true
			}
			out.ActiveStep = snap.activeStep
			if !snap.startedAt.IsZero() {
				out.ElapsedSec = max(int64(now.Sub(snap.startedAt).Seconds()), 0)
			}
			if !snap.lastEventAt.IsZero() && snap.lastEventAt.After(out.LastActivityAt) {
				out.LastActivityAt = snap.lastEventAt
			}
			if snap.pendingPrompts > out.PendingPrompts {
				out.PendingPrompts = snap.pendingPrompts
			}
			out.Stalled = snap.stalled
			out.StalledSec = snap.stalledSec
		}
	}
	return out, nil
}

func (b *daemonChannelChatBridge) StopSession(ctx context.Context, sessionID string) (bool, error) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return false, errors.New("session_id is required")
	}
	svc, err := b.d.ensureChatService(ctx)
	if err != nil {
		return false, err
	}
	wasBusy := svc.IsSessionLiveRunning(sid)
	if !wasBusy {
		if st, serr := svc.GetState(ctx, sid); serr == nil && strings.TrimSpace(st.ActiveTurnItemID) != "" {
			wasBusy = true
		}
	}
	rt := b.d.currentChannelsRuntime()
	if !wasBusy && rt != nil && rt.activeStreamerForSession(sid) != nil {
		wasBusy = true
	}
	if err := svc.StopSession(ctx, sid); err != nil {
		return false, err
	}
	if rt != nil {
		if aborted := rt.abortQueuedStreamersForSession(sid, "已由用户通过 /stop 中止"); aborted > 0 {
			wasBusy = true
		}
	}
	return wasBusy, nil
}

func formatChannelToolLabel(it chatjournal.WireItem) string {
	name := strings.TrimSpace(it.ToolName)
	if name == "" {
		name = "工具调用"
	}
	if fp := strings.TrimSpace(it.FilePath); fp != "" {
		base := filepath.Base(fp)
		if base != "" && base != "." && base != string(filepath.Separator) {
			name = name + " (" + base + ")"
		}
	}
	runes := []rune(name)
	if len(runes) > 48 {
		return string(runes[:47]) + "…"
	}
	return name
}

func formatDurationCompact(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	m := sec / 60
	s := sec % 60
	if m < 60 {
		return fmt.Sprintf("%dm%02ds", m, s)
	}
	h := m / 60
	m = m % 60
	return fmt.Sprintf("%dh%02dm", h, m)
}
