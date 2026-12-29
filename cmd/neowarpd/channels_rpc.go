package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots"
	"github.com/Rycen7822/NeoWarp/core/bots/control"
	botsservice "github.com/Rycen7822/NeoWarp/core/bots/service"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	"github.com/Rycen7822/NeoWarp/core/controlspec"
	"github.com/Rycen7822/NeoWarp/core/feeds"
	"github.com/Rycen7822/NeoWarp/core/livestream"
	"github.com/Rycen7822/NeoWarp/core/openui"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/core/sqliteinspect"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	channelChatStreamTimeout = 15 * time.Minute
	channelChatFlushInterval = 500 * time.Millisecond
)

type channelsRuntime struct {
	host            *channels.PluginHost
	secrets         *channels.SecretStore
	store           *channels.Store
	evaluator       *channels.OpenUISurfaceEvaluator
	watch           *channels.WatchManager
	router          *channels.Router
	botBridge       *daemonChannelBotBridge
	approvalPushMu  sync.Mutex
	pushedApprovals map[string]struct{}
	lifeCtx         context.Context
	lifeCancel      context.CancelFunc
	shutOnce        sync.Once
}

func (rt *channelsRuntime) Shutdown(ctx context.Context) error {
	if rt == nil {
		return nil
	}
	var err error
	rt.shutOnce.Do(func() {
		if rt.lifeCancel != nil {
			rt.lifeCancel()
		}
		if rt.watch != nil {
			rt.watch.Stop()
		}
		if rt.evaluator != nil {
			rt.evaluator.Close()
		}
		if rt.host != nil {
			shutCtx := ctx
			if shutCtx == nil {
				var cancel context.CancelFunc
				shutCtx, cancel = context.WithTimeout(context.Background(), channels.DefaultShutdownTimeout)
				defer cancel()
			}
			err = rt.host.ShutdownAll(shutCtx)
		}
	})
	return err
}

func (d *Daemon) loadSettingsForDaemon(ctx context.Context) config.Settings {
	fs, err := config.NewFileStore(d.cfg.DataDir)
	if err != nil {
		return config.DefaultSettings()
	}
	st, err := fs.Load(ctx)
	if err != nil {
		return config.DefaultSettings()
	}
	return st
}

func daemonLivestreamPolicy(st config.Settings) livestream.Policy {
	return livestream.Policy{
		DefaultMaxPoints:    st.EffectiveLiveUIMaxPoints(),
		IdleSlowdownSec:     st.EffectiveLiveUIIdleSlowdownSec(),
		LoopbackHTTPEnabled: st.EffectiveLiveUILoopbackHTTPEnabled(),
	}
}

func daemonOpenUILivePolicy(st config.Settings) openui.LivePolicy {
	return openui.LivePolicy{
		MinRefreshSeconds:   st.EffectiveLiveUIMinRefreshSec(),
		IdleSlowdownSeconds: st.EffectiveLiveUIIdleSlowdownSec(),
		AutoPauseInactive:   st.EffectiveLiveUIAutoPauseInactive(),
		MaxPollingQueries:   openui.DefaultLivePolicy().MaxPollingQueries,
	}.Normalize()
}

func (d *Daemon) ensureLivestreamRegistry() *livestream.Registry {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.svcDraining || d.draining.Load() {
		return nil
	}
	if d.livestreamReg != nil {
		return d.livestreamReg
	}
	st := d.loadSettingsForDaemon(context.Background())
	probe := projects.NewWSLProbe("", nil)
	reg := livestream.NewRegistry(livestream.Options{
		Policy: daemonLivestreamPolicy(st),
		IsWSLDistroRunning: func(ctx context.Context, distro string) bool {
			if d.draining.Load() {
				return false
			}
			state, err := probe.DistroState(ctx, distro)
			return err == nil && state == projects.DistroRunning
		},
		SQLiteQueryRO: func(ctx context.Context, dbPath, query string, maxRows, timeoutMS int) (livestream.SQLiteQueryResult, error) {
			out, err := sqliteinspect.QueryRO(ctx, dbPath, query, maxRows, timeoutMS)
			if err != nil {
				return livestream.SQLiteQueryResult{}, err
			}
			return livestream.SQLiteQueryResult{
				Path:      out.Path,
				Columns:   out.Columns,
				Rows:      out.Rows,
				RowCount:  out.RowCount,
				Truncated: out.Truncated,
				Latest:    out.Latest,
			}, nil
		},
	})
	d.livestreamReg = reg
	return reg
}

func (d *Daemon) updateLivestreamPolicy(st config.Settings) {
	d.svcMu.Lock()
	reg := d.livestreamReg
	d.svcMu.Unlock()
	if reg != nil {
		reg.SetPolicy(daemonLivestreamPolicy(st))
	}
}

func (d *Daemon) closeLivestreamRegistry() {
	d.svcMu.Lock()
	reg := d.livestreamReg
	d.livestreamReg = nil
	d.svcMu.Unlock()
	if reg != nil {
		reg.Close()
	}
}

func (d *Daemon) daemonFeedRead(ctx context.Context, args map[string]any) (any, error) {
	sup := d.ensureFeedSupervisor()
	if sup == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	rawID, _ := args["id"].(string)
	if strings.TrimSpace(rawID) == "" {
		rawID, _ = args["feed_id"].(string)
	}
	feedID := strings.TrimSpace(rawID)
	if feedID == "" {
		return nil, livestream.ErrToolNotAllowed
	}
	var metrics []string
	switch v := args["metrics"].(type) {
	case []string:
		metrics = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				metrics = append(metrics, s)
			}
		}
	}
	target := d.resolveTargetWithHydration(ctx, sup, feedID, "", "")
	var (
		snap feeds.Snapshot
		err  error
	)
	if openui.IsForcedRefresh(ctx) {
		snap, err = sup.Refresh(ctx, target, metrics)
	} else {
		snap, err = sup.Read(ctx, target, metrics)
	}
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

type daemonTerminalReader struct {
	d *Daemon
}

func (r daemonTerminalReader) callTerminalOp(op string, args map[string]any, out any) bool {
	if r.d == nil || r.d.server == nil || !r.d.server.HasDesktop() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()
	return r.d.server.CallDesktop(ctx, rpcv1.MethodDesktopTerminalOp, map[string]any{
		"op":   op,
		"args": args,
	}, out) == nil
}

func (r daemonTerminalReader) ListPanes() []livestream.TerminalPaneInfo {
	var res struct {
		Panes []struct {
			PaneID      string `json:"pane_id"`
			Title       string `json:"title"`
			CWD         string `json:"cwd"`
			Active      bool   `json:"active"`
			HasTerminal bool   `json:"has_terminal"`
		} `json:"panes"`
	}
	if !r.callTerminalOp("terminal.list", map[string]any{}, &res) {
		return nil
	}
	out := make([]livestream.TerminalPaneInfo, 0, len(res.Panes))
	for _, p := range res.Panes {
		out = append(out, livestream.TerminalPaneInfo{
			PaneID:  p.PaneID,
			Title:   p.Title,
			CWD:     p.CWD,
			Running: p.HasTerminal,
			Active:  p.Active,
		})
	}
	return out
}

func (r daemonTerminalReader) ReadPane(paneID string) (string, string, bool, bool) {
	var res struct {
		PaneID string `json:"pane_id"`
		Text   string `json:"text"`
	}
	if !r.callTerminalOp("terminal.read", map[string]any{"pane_id": paneID, "lines": 200}, &res) {
		return "", "", false, false
	}
	title := res.PaneID
	if title == "" {
		title = paneID
	}
	return res.Text, title, true, true
}

type daemonPreviewCapturer struct {
	d *Daemon
}

func (c daemonPreviewCapturer) CapturePreview(
	ctx context.Context,
	req channelv1.CapturePreviewParams,
) (channelv1.CapturePreviewResult, error) {
	exec := c.d.effectiveUIExecutor()
	if exec == nil {
		return channelv1.CapturePreviewResult{Available: false, Reason: "desktop_offline"}, nil
	}
	capCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	receipt, err := exec.ExecuteUIAction(capCtx, control.UIActionRequest{
		Kind:          control.UIActionPreviewCapture,
		CaptureKind:   req.Kind,
		CaptureSource: req.Source,
		CaptureWidth:  req.Width,
		CaptureHeight: req.Height,
		CaptureDark:   strings.EqualFold(strings.TrimSpace(req.Theme), "dark"),
	})
	if err != nil {
		if errors.Is(err, control.ErrRendererUnavailable) || errors.Is(err, ipc.ErrNoDesktopRegistered) {
			return channelv1.CapturePreviewResult{Available: false, Reason: "desktop_offline"}, nil
		}
		return channelv1.CapturePreviewResult{Available: false, Reason: err.Error()}, nil
	}
	if strings.TrimSpace(receipt.CapturePNGBase64) == "" {
		return channelv1.CapturePreviewResult{Available: false, Reason: "empty_capture"}, nil
	}
	return channelv1.CapturePreviewResult{
		Available: true,
		MIMEType:  "image/png",
		PNGBase64: receipt.CapturePNGBase64,
		Width:     receipt.CaptureWidth,
		Height:    receipt.CaptureHeight,
	}, nil
}

type daemonChannelAllowlist struct {
	mu      sync.Mutex
	dataDir string
}

func (a *daemonChannelAllowlist) AllowedSenders(channelID string) []string {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	if cid == "" {
		return nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	cfg, ok := loadChannelConfigFile(context.Background(), a.dataDir, cid)
	if !ok {
		return nil
	}
	return slices.Clone(cfg.AllowedSenders)
}

func (a *daemonChannelAllowlist) AddAllowedSender(ctx context.Context, channelID, senderID string) error {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	sid := strings.TrimSpace(senderID)
	if cid == "" || sid == "" {
		return errors.New("channels: channel_id and sender_id are required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return updateChannelConfigFile(ctx, a.dataDir, cid, func(prev config.ChannelConfig) config.ChannelConfig {
		cfg := prev.Clone()
		if !slices.Contains(cfg.AllowedSenders, sid) {
			cfg.AllowedSenders = append(cfg.AllowedSenders, sid)
		}
		return cfg
	})
}

func loadChannelConfigFile(ctx context.Context, dataDir, cid string) (config.ChannelConfig, bool) {
	fs, err := config.NewFileStore(dataDir)
	if err != nil {
		return config.ChannelConfig{}, false
	}
	st, err := fs.Load(ctx)
	if err != nil {
		return config.ChannelConfig{}, false
	}
	cfg, ok := st.Channels[cid]
	return cfg, ok
}

func updateChannelConfigFile(
	ctx context.Context,
	dataDir, cid string,
	update func(prev config.ChannelConfig) config.ChannelConfig,
) error {
	fs, err := config.NewFileStore(dataDir)
	if err != nil {
		return err
	}
	st, err := fs.Load(ctx)
	if err != nil && !errors.Is(err, config.ErrCorruptFile) {
		return err
	}
	if st.Channels == nil {
		st.Channels = make(map[string]config.ChannelConfig)
	}
	st.Channels[cid] = update(st.Channels[cid]).Normalized()
	return fs.Save(ctx, st)
}

type daemonChannelBindingConfig struct {
	d *Daemon
}

func (c *daemonChannelBindingConfig) DefaultBotBinding(channelID string) (string, string) {
	if c == nil || c.d == nil {
		return "", config.ChannelBotSessionPerThread
	}
	cid := strings.ToLower(strings.TrimSpace(channelID))
	st := c.d.loadSettingsForDaemon(context.Background())
	cfg, ok := st.Channels[cid]
	if !ok {
		return "", config.ChannelBotSessionPerThread
	}
	return strings.TrimSpace(cfg.DefaultBotID), config.NormalizeChannelBotSessionMode(cfg.BotSessionMode)
}

type daemonChannelBotBridge struct {
	d *Daemon
}

func (b *daemonChannelBotBridge) ListBots(ctx context.Context) ([]channels.BotSummary, error) {
	svc, err := b.d.ensureBotsService(ctx)
	if err != nil {
		return nil, err
	}
	list, err := svc.ListBots(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]channels.BotSummary, 0, len(list))
	for _, item := range list {
		out = append(out, channels.BotSummary{
			ID:     item.ID,
			Slug:   item.Slug,
			Name:   item.Name,
			Agent:  item.Agent,
			Paused: item.Paused,
		})
	}
	return out, nil
}

func resolveDaemonBotByRef(ctx context.Context, svc *botsservice.Service, ref string) (bots.Bot, error) {
	clean := strings.TrimSpace(ref)
	if clean == "" {
		return bots.Bot{}, errors.New("bot reference is required")
	}
	if bot, err := svc.GetBot(ctx, clean); err == nil {
		return bot, nil
	}
	list, err := svc.ListBots(ctx)
	if err != nil {
		return bots.Bot{}, err
	}
	for _, item := range list {
		if strings.EqualFold(item.ID, clean) || strings.EqualFold(item.Slug, clean) {
			return item, nil
		}
	}
	for _, item := range list {
		if strings.EqualFold(strings.TrimSpace(item.Name), clean) {
			return item, nil
		}
	}
	return bots.Bot{}, fmt.Errorf("bot %q not found", clean)
}

func channelThreadBotChatID(channelID, threadID string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(channelID)) + "\x00" + strings.TrimSpace(threadID)))
	return "ch-" + hex.EncodeToString(sum[:6])
}

func isOpenChatSession(sess chatjournal.Session) bool {
	return sess.ClosedAt == nil || sess.ClosedAt.IsZero()
}

func (b *daemonChannelBotBridge) EnsureBotSession(
	ctx context.Context,
	req channels.BotSessionRequest,
) (channels.BotSessionResult, error) {
	botSvc, err := b.d.ensureBotsService(ctx)
	if err != nil {
		return channels.BotSessionResult{}, err
	}
	bot, err := resolveDaemonBotByRef(ctx, botSvc, req.BotRef)
	if err != nil {
		return channels.BotSessionResult{}, err
	}
	if bot.Paused {
		return channels.BotSessionResult{}, fmt.Errorf("bot %q is paused", firstNonEmptyStr(bot.Name, bot.Slug, bot.ID))
	}

	mode := channels.NormalizeBotSessionMode(req.SessionMode)
	prefix := "bot-" + strings.TrimSpace(bot.ID) + "-"
	homeSessionID := prefix + "default"
	existing := strings.TrimSpace(req.ExistingSessionID)
	if !req.ForceNew && existing != "" && strings.HasPrefix(existing, prefix) {
		modeMatch := (mode == channels.BotSessionModeHome && existing == homeSessionID) ||
			(mode == channels.BotSessionModePerThread && existing != homeSessionID)
		if modeMatch {
			if chatSvc, cerr := b.d.ensureChatService(ctx); cerr == nil {
				if snap, gerr := chatSvc.GetSession(ctx, existing); gerr == nil && isOpenChatSession(snap.Session) {
					return channels.BotSessionResult{
						BotID:       bot.ID,
						BotSlug:     bot.Slug,
						BotName:     bot.Name,
						SessionID:   snap.Session.ID,
						WorkspaceID: snap.Session.WorkspaceID,
					}, nil
				}
			}
		}
	}

	var chatID, title string
	switch {
	case mode == channels.BotSessionModeHome && !req.ForceNew:
		chatID = "default"
	case req.ForceNew:
		chatID = "ch-" + newChannelShortID("s")
		title = fmt.Sprintf("Channel %s", req.ChannelID)
	default:
		chatID = channelThreadBotChatID(req.ChannelID, req.ExternalThreadID)
		title = fmt.Sprintf("Channel %s", req.ChannelID)
	}

	rec, err := botSvc.CreateSession(ctx, rpcv1.BotSessionCreateParams{
		BotID:        bot.ID,
		ChatID:       chatID,
		Title:        title,
		WorkspaceDir: bot.Folder,
	})
	if err != nil {
		return channels.BotSessionResult{}, err
	}
	b.d.publishBotSessionChanged(bot.ID, rec.SessionID, rec.ChatID)
	return channels.BotSessionResult{
		BotID:     bot.ID,
		BotSlug:   bot.Slug,
		BotName:   bot.Name,
		SessionID: rec.SessionID,
	}, nil
}

type daemonChannelChatBridge struct {
	d       *Daemon
	host    *channels.PluginHost
	lifeCtx context.Context
}

func (b *daemonChannelChatBridge) ListSessions(ctx context.Context) ([]channels.ChatSessionSummary, error) {
	svc, err := b.d.ensureChatService(ctx)
	if err != nil {
		return nil, err
	}
	sessions, err := svc.ListSessions(ctx, chat.ListSessionsRequest{Limit: 20})
	if err != nil {
		return nil, err
	}
	out := make([]channels.ChatSessionSummary, 0, len(sessions))
	for _, s := range sessions {
		title := strings.TrimSpace(s.Title)
		if title == "" {
			title = s.ID
		}
		out = append(out, channels.ChatSessionSummary{
			SessionID:   s.ID,
			Title:       title,
			WorkspaceID: s.WorkspaceID,
			Status:      s.ClaimStatus,
		})
	}
	return out, nil
}

func (b *daemonChannelChatBridge) SendMessage(
	ctx context.Context,
	req channels.ChatForwardRequest,
) (channels.ChatForwardResult, error) {
	svc, err := b.d.ensureChatService(ctx)
	if err != nil {
		return channels.ChatForwardResult{}, err
	}
	sessionID := strings.TrimSpace(req.ChatSessionID)
	botID := strings.TrimSpace(req.BotID)
	workspaceID := ""
	if sessionID != "" {
		if snap, gerr := svc.GetSession(ctx, sessionID); gerr == nil && isOpenChatSession(snap.Session) {
			workspaceID = snap.Session.WorkspaceID
		} else if botID != "" {
			return channels.ChatForwardResult{}, fmt.Errorf("bot session %s unavailable: %w", sessionID, gerr)
		} else {
			sessionID = ""
		}
	}
	if sessionID == "" {
		if botID != "" {
			return channels.ChatForwardResult{}, errors.New("bound bot session_id is required")
		}
		settings := b.d.loadSettingsForDaemon(ctx)
		snap, cerr := svc.CreateSession(ctx, chat.CreateSessionRequest{
			ProviderKind: settings.EffectiveChatDefaultAgent(),
			Title:        fmt.Sprintf("Channel %s", req.ChannelID),
		})
		if cerr != nil {
			return channels.ChatForwardResult{}, cerr
		}
		sessionID = snap.Session.ID
		workspaceID = snap.Session.WorkspaceID
	}

	sendReq := chat.SendRequest{
		SessionID: sessionID,
		Text:      req.Text,
		Mode:      delivery.ModeQueue,
	}
	if botID != "" {
		if botSvc, berr := b.d.ensureBotsService(ctx); berr == nil {
			if bot, gerr := botSvc.GetBot(ctx, botID); gerr == nil {
				sendReq.TargetAgent = bot.Agent
				sendReq.Model = bot.Model
				sendReq.Effort = bot.Effort
				sendReq.RequestedPermission = delivery.PermissionMode(bot.PermissionMode)
			}
		}
	}

	replyID := newChannelShortID("reply")
	subID := "channel-reply:" + replyID
	stream := newChannelReplyStreamer(b.d, b.host, svc, sessionID, subID, replyID, req.ChannelID, req.ExternalThreadID, "")
	stream.Start()

	if _, serr := svc.Send(ctx, sendReq); serr != nil {
		stream.Abort("")
		return channels.ChatForwardResult{}, serr
	}
	return channels.ChatForwardResult{
		ChatSessionID: sessionID,
		WorkspaceID:   workspaceID,
	}, nil
}

func (b *daemonChannelChatBridge) ResolveApproval(_ context.Context, req channels.ApprovalDecisionRequest) error {
	eng := b.d.policyEngine()
	if eng == nil {
		return errors.New("policy engine unavailable")
	}
	actor := fmt.Sprintf("channel:%s:%s", req.ChannelID, req.SenderID)
	var err error
	if req.Approve {
		_, err = eng.Approve(req.ApprovalID, policy.ApproveOptions{
			ApprovedBy: actor,
			SingleUse:  true,
			Note:       req.Reason,
		})
	} else {
		err = eng.Deny(req.ApprovalID, actor, req.Reason)
	}
	if err == nil && b.d.server != nil {
		_, _ = b.d.server.PublishEvent("approval", "approval.resolved", map[string]any{
			"request_id": req.ApprovalID,
			"approved":   req.Approve,
			"actor":      actor,
			"reason":     req.Reason,
		})
	}
	return err
}

const methodChannelReplyForward = "channel.reply.forward"

type channelReplyForwardParams struct {
	ChannelID string                    `json:"channel_id"`
	Reply     channelv1.ChatReplyParams `json:"reply"`
}

type channelReplyUpdate struct {
	text string
	done bool
	err  string
}

type channelReplyStreamer struct {
	d         *Daemon
	parentCtx context.Context
	host      *channels.PluginHost
	svc       *chat.Service
	sessionID string
	subID     string
	replyID   string
	channelID string
	threadID  string
	prefix    string

	mu          sync.Mutex
	itemOrder   []string
	itemTexts   map[string]string
	seenRun     bool
	closed      bool
	releaseHold func()
	updates     chan channelReplyUpdate
	abortCh     chan string
	abortOnce   sync.Once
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
	return &channelReplyStreamer{
		d:         d,
		parentCtx: d.channelReplyParentCtx(),
		host:      host,
		svc:       svc,
		sessionID: sessionID,
		subID:     subID,
		replyID:   replyID,
		channelID: channelID,
		threadID:  threadID,
		prefix:    prefix,
		itemTexts: make(map[string]string),
		updates:   make(chan channelReplyUpdate, 1),
		abortCh:   make(chan string, 1),
	}
}

func (s *channelReplyStreamer) Start() {
	s.svc.SubscribeWire(s.sessionID, s.subID, s.onWireEvent)
	go s.run()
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

func (s *channelReplyStreamer) onWireEvent(ev chatjournal.WireEvent) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if ev.TurnRunning {
		s.seenRun = true
	}
	changed := false
	for _, it := range ev.Items {
		if !strings.EqualFold(it.Role, "assistant") || it.ItemID == "" {
			continue
		}
		if it.Kind != chatjournal.ItemKindMessage {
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
			changed = true
		} else if it.Text != "" {
			s.itemTexts[it.ItemID] = it.Text
			changed = true
		}
	}
	done := ev.Type == chatjournal.WireEventEnd || (s.seenRun && !ev.TurnRunning && len(s.itemOrder) > 0)
	if !changed && !done {
		return true
	}
	text := s.buildCombinedTextLocked()
	if done {
		s.closed = true
		if text != "" {
			s.acquireFinalDeliveryHoldLocked()
		}
	}
	select {
	case <-s.updates:
	default:
	}
	s.updates <- channelReplyUpdate{text: text, done: done}
	return !done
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

func (s *channelReplyStreamer) run() {
	defer s.releaseFinalDeliveryHold()
	ctx, cancel := context.WithTimeout(s.parentCtx, channelChatStreamTimeout)
	defer cancel()
	ticker := time.NewTicker(channelChatFlushInterval)
	defer ticker.Stop()

	var (
		extRef   json.RawMessage
		started  bool
		lastSent string
		latest   string
		dirty    bool
	)
	sendReply := func(phase channelv1.ChatReplyPhase, text, errMsg string) {
		if strings.TrimSpace(s.threadID) == "" {
			return
		}
		reply := channelv1.ChatReplyParams{
			ReplyID:          s.replyID,
			ExternalThreadID: s.threadID,
			ExternalRef:      extRef,
			Phase:            phase,
			Text:             text,
			Error:            errMsg,
		}
		var (
			res channelv1.ChatReplyResult
			err error
		)
		localAllowed := s.host != nil && (s.d == nil || !s.d.handoffDraining.Load())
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
	}

	for {
		select {
		case errMsg := <-s.abortCh:
			if started || errMsg != "" {
				sendReply(channelv1.ChatReplyError, latest, errMsg)
			}
			return
		case <-ctx.Done():
			if started {
				sendReply(channelv1.ChatReplyFinish, latest, "")
			}
			return
		case upd := <-s.updates:
			latest = upd.text
			dirty = latest != lastSent
			if upd.done {
				if latest != "" || started {
					sendReply(channelv1.ChatReplyFinish, latest, upd.err)
				}
				return
			}
			if !started && latest != "" {
				started = true
				lastSent = latest
				dirty = false
				sendReply(channelv1.ChatReplyStart, latest, "")
			}
		case <-ticker.C:
			if !dirty || latest == "" {
				continue
			}
			phase := channelv1.ChatReplyDelta
			if !started {
				phase = channelv1.ChatReplyStart
				started = true
			}
			lastSent = latest
			dirty = false
			sendReply(phase, latest, "")
		}
	}
}

func (d *Daemon) ensureChannelsRuntime(ctx context.Context) (*channelsRuntime, error) {
	d.svcMu.Lock()
	if d.channelsRT != nil {
		rt := d.channelsRT
		d.svcMu.Unlock()
		return rt, nil
	}
	if d.svcDraining || d.draining.Load() {
		d.svcMu.Unlock()
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	db, err := d.ensureLazyDBLocked(ctx)
	d.svcMu.Unlock()
	if err != nil {
		return nil, err
	}

	dataDir, err := d.surfaceDataDir()
	if err != nil || strings.TrimSpace(dataDir) == "" {
		dataDir = d.cfg.DataDir
	}
	reg := d.ensureLivestreamRegistry()
	settings := d.loadSettingsForDaemon(ctx)

	chStore := channels.NewStore(db)
	secrets := channels.NewSecretStore(dataDir, nil)
	host := channels.NewHost(channels.HostOptions{})
	_, _ = host.LoadManifests(dataDir)

	evaluator := channels.NewOpenUISurfaceEvaluator(channels.OpenUIEvaluatorOptions{
		DataDir:    dataDir,
		Livestream: reg,
		TerminalReader: func() livestream.TerminalReader {
			if d.server == nil || !d.server.HasDesktop() {
				return nil
			}
			return daemonTerminalReader{d: d}
		},
		FeedRead:     d.daemonFeedRead,
		ListBotHomes: d.listBotHomeDirsForPrompts,
		Policy:       daemonOpenUILivePolicy(settings),
	})
	watch := channels.NewWatchManager(channels.WatchOptions{
		Store:     chStore,
		Evaluator: evaluator,
		Deliverer: host,
		Previewer: daemonPreviewCapturer{d: d},
	})
	lifeCtx, lifeCancel := context.WithCancel(context.Background())
	allowlist := &daemonChannelAllowlist{dataDir: dataDir}
	bindingCfg := &daemonChannelBindingConfig{d: d}
	botBridge := &daemonChannelBotBridge{d: d}
	chatBridge := &daemonChannelChatBridge{d: d, host: host, lifeCtx: lifeCtx}
	router := channels.NewRouter(channels.RouterOptions{
		Store:          chStore,
		Host:           host,
		Watch:          watch,
		Allowlist:      allowlist,
		Chat:           chatBridge,
		Bots:           botBridge,
		BindingConfig:  bindingCfg,
		ActionExecutor: d.executeChannelSurfaceAction,
	})

	handlers := router.InboundHandlers()
	handlers.OnStatus = func(channelID string, note channelv1.ChannelStatusNotification) {
		d.publishChannelStatusEvent(channelID, note.State, firstNonEmptyStr(note.Error, note.Details), note.LatencyMs)
	}
	host.SetInboundHandlers(handlers)

	rt := &channelsRuntime{
		host:            host,
		secrets:         secrets,
		store:           chStore,
		evaluator:       evaluator,
		watch:           watch,
		router:          router,
		botBridge:       botBridge,
		pushedApprovals: make(map[string]struct{}),
		lifeCtx:         lifeCtx,
		lifeCancel:      lifeCancel,
	}

	d.svcMu.Lock()
	if d.svcDraining || d.draining.Load() {
		d.svcMu.Unlock()
		_ = rt.Shutdown(context.Background())
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.channelsRT != nil {
		existing := d.channelsRT
		d.svcMu.Unlock()
		_ = rt.Shutdown(context.Background())
		return existing, nil
	}
	d.channelsRT = rt
	d.svcMu.Unlock()

	if pol := d.policyEngine(); pol != nil {
		pol.SetOnPendingApproval(d.onPolicyPendingApproval)
	}

	if err := watch.Start(ctx); err != nil && d.logger != nil {
		d.logger.Warn("start channel watch manager", "err", err)
	}
	return rt, nil
}

type botChannelTarget struct {
	ChannelID        string
	ExternalThreadID string
}

func (d *Daemon) resolveBotChannelTargets(ctx context.Context, rt *channelsRuntime, botID string) []botChannelTarget {
	cleanBot := strings.TrimSpace(botID)
	if d == nil || rt == nil || rt.store == nil || cleanBot == "" {
		return nil
	}
	settings := d.loadSettingsForDaemon(ctx)
	if len(settings.Channels) == 0 {
		return nil
	}
	bindings, err := rt.store.ListChatBindings(ctx, "")
	if err != nil || len(bindings) == 0 {
		return nil
	}

	seen := make(map[string]struct{})
	coveredCh := make(map[string]struct{})
	var targets []botChannelTarget
	addTarget := func(cid, tid string) {
		key := cid + "\x00" + tid
		if cid == "" || tid == "" {
			return
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		coveredCh[cid] = struct{}{}
		targets = append(targets, botChannelTarget{ChannelID: cid, ExternalThreadID: tid})
	}

	botPrefix := "bot-" + cleanBot + "-"
	for _, b := range bindings {
		cid := strings.ToLower(strings.TrimSpace(b.ChannelID))
		cfg, ok := settings.Channels[cid]
		if !ok || !cfg.Enabled {
			continue
		}
		meta := channels.ParseChatBindingMeta(b.Metadata)
		if strings.EqualFold(meta.BotID, cleanBot) || strings.HasPrefix(strings.TrimSpace(b.ChatSessionID), botPrefix) {
			addTarget(cid, strings.TrimSpace(b.ExternalThreadID))
		}
	}

	for cid, cfg := range settings.Channels {
		normID := strings.ToLower(strings.TrimSpace(cid))
		if !cfg.Enabled || !strings.EqualFold(strings.TrimSpace(cfg.DefaultBotID), cleanBot) {
			continue
		}
		if _, already := coveredCh[normID]; already {
			continue
		}
		var fallbackThread string
		for _, b := range bindings {
			if !strings.EqualFold(strings.TrimSpace(b.ChannelID), normID) {
				continue
			}
			tid := strings.TrimSpace(b.ExternalThreadID)
			if tid == "" {
				continue
			}
			if fallbackThread == "" {
				fallbackThread = tid
			}
			meta := channels.ParseChatBindingMeta(b.Metadata)
			if !meta.BypassDefaultBot && (meta.BotID == "" || strings.EqualFold(meta.BotID, cleanBot)) {
				addTarget(normID, tid)
				fallbackThread = ""
				break
			}
		}
		if fallbackThread != "" {
			addTarget(normID, fallbackThread)
		}
	}
	return targets
}

func (d *Daemon) currentChannelsRuntime() *channelsRuntime {
	d.svcMu.Lock()
	rt := d.channelsRT
	d.svcMu.Unlock()
	return rt
}

func (d *Daemon) onPolicyPendingApproval(pending policy.PendingApproval) {
	if d == nil || d.draining.Load() || strings.TrimSpace(pending.BotID) == "" {
		return
	}
	rt := d.currentChannelsRuntime()
	if rt == nil || rt.host == nil || rt.store == nil {
		return
	}
	reqID := strings.TrimSpace(pending.RequestID)
	if reqID == "" {
		return
	}
	rt.approvalPushMu.Lock()
	if _, dup := rt.pushedApprovals[reqID]; dup {
		rt.approvalPushMu.Unlock()
		return
	}
	if len(rt.pushedApprovals) >= 1024 {
		clear(rt.pushedApprovals)
	}
	rt.pushedApprovals[reqID] = struct{}{}
	rt.approvalPushMu.Unlock()

	go d.pushBotApprovalToChannels(rt, pending)
}

func (d *Daemon) pushBotApprovalToChannels(rt *channelsRuntime, pending policy.PendingApproval) {
	parentCtx := rt.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
	defer cancel()

	targets := d.resolveBotChannelTargets(ctx, rt, pending.BotID)
	if len(targets) == 0 {
		return
	}

	botLabel := strings.TrimSpace(pending.BotID)
	if botSvc, err := d.ensureBotsService(ctx); err == nil {
		if bot, gerr := botSvc.GetBot(ctx, pending.BotID); gerr == nil {
			botLabel = firstNonEmptyStr(bot.Name, bot.Slug, bot.ID)
		}
	}

	summary := firstNonEmptyStr(pending.Preview.Summary, pending.Reason, string(pending.Action))
	if cmd := strings.TrimSpace(pending.Preview.CommandPreview); cmd != "" && !strings.Contains(summary, cmd) {
		summary += "\n\n`" + cmd + "`"
	}
	risk := string(pending.RequiredLevel)
	switch pending.RequiredLevel {
	case policy.LevelL3:
		risk = "high"
	case policy.LevelL2:
		risk = "medium"
	}

	for _, target := range targets {
		_, err := rt.host.PromptApproval(ctx, target.ChannelID, channelv1.ApprovalPromptParams{
			ApprovalID:       pending.RequestID,
			ExternalThreadID: target.ExternalThreadID,
			Title:            fmt.Sprintf("Approval Required · %s", botLabel),
			Summary:          summary,
			RiskLevel:        risk,
			ActionID:         string(pending.Action),
			Params: map[string]any{
				"approval_id": pending.RequestID,
				"bot_id":      pending.BotID,
			},
		})
		if err != nil && d.logger != nil {
			d.logger.Warn("push bot approval card to channel failed",
				"channel", target.ChannelID, "bot_id", pending.BotID, "request_id", pending.RequestID, "err", err)
		}
	}
}

func (d *Daemon) attachChannelBotTurnPush(
	ctx context.Context,
	chatSvc *chat.Service,
	bot bots.Bot,
	sessionID, title, kind string,
) []*channelReplyStreamer {
	if d == nil || chatSvc == nil || d.draining.Load() {
		return nil
	}
	if kind != "automation" && kind != "look_around" {
		return nil
	}
	rt := d.currentChannelsRuntime()
	if rt == nil || rt.host == nil || rt.store == nil {
		return nil
	}
	targets := d.resolveBotChannelTargets(ctx, rt, bot.ID)
	if len(targets) == 0 {
		return nil
	}
	botLabel := firstNonEmptyStr(bot.Name, bot.Slug, bot.ID)
	runLabel := firstNonEmptyStr(title, kind)
	prefix := fmt.Sprintf("**[%s · %s]**\n\n", botLabel, runLabel)
	streamers := make([]*channelReplyStreamer, 0, len(targets))
	for _, target := range targets {
		replyID := newChannelShortID("botpush")
		subID := "channel-botpush:" + replyID
		st := newChannelReplyStreamer(d, rt.host, chatSvc, sessionID, subID, replyID, target.ChannelID, target.ExternalThreadID, prefix)
		st.Start()
		streamers = append(streamers, st)
	}
	return streamers
}

func (d *Daemon) startEnabledChannels(ctx context.Context) {
	if d == nil || d.cfg.Role == RoleTools {
		return
	}
	st := d.loadSettingsForDaemon(ctx)
	hasEnabled := false
	for _, c := range st.Channels {
		if c.Enabled {
			hasEnabled = true
			break
		}
	}
	if !hasEnabled {
		return
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		if d.logger != nil {
			d.logger.Warn("init channels runtime on startup", "err", err)
		}
		return
	}
	for _, m := range rt.host.ListManifests() {
		cfg, ok := st.Channels[m.ID]
		if !ok || !cfg.Enabled {
			continue
		}
		secrets, _ := rt.secrets.GetChannelSecrets(m.ID)
		if cerr := rt.host.Configure(ctx, m.ID, channelv1.ConfigureParams{
			Enabled:  true,
			Settings: stripSecretSettings(m.ConfigSchema, cfg.Settings),
			Secrets:  secrets,
		}); cerr != nil && d.logger != nil {
			d.logger.Warn("autostart channel plugin failed", "channel", m.ID, "err", cerr)
		}
	}
}

func (d *Daemon) shutdownChannels(ctx context.Context) {
	if d == nil {
		return
	}
	if pol := d.policyEngine(); pol != nil {
		pol.SetOnPendingApproval(nil)
	}
	d.svcMu.Lock()
	rt := d.channelsRT
	d.channelsRT = nil
	d.svcMu.Unlock()
	if rt != nil {
		_ = rt.Shutdown(ctx)
	}
}

func (d *Daemon) reloadChannelManifests(dataDir string) (string, int, error) {
	rt := d.currentChannelsRuntime()
	if rt == nil {
		list, err := channels.DiscoverManifests(dataDir)
		return "channels", len(list), err
	}
	n, err := rt.host.LoadManifests(dataDir)
	return "channels", n, err
}

func (d *Daemon) executeChannelSurfaceAction(
	ctx context.Context,
	channelID string,
	params channelv1.InboundActionParams,
) (channelv1.InboundActionResult, error) {
	switch strings.ToLower(strings.TrimSpace(params.ActionID)) {
	case "terminal.send":
		if d.server == nil || !d.server.HasDesktop() {
			return channelv1.InboundActionResult{OK: false, Error: "desktop terminal offline"}, nil
		}
		op, ok := controlspec.LookupByName("terminal.send")
		if !ok {
			return channelv1.InboundActionResult{OK: false, Error: "terminal.send unavailable"}, nil
		}
		if _, err := d.dispatchTerminalOp(ctx, op, params.Params); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Command sent"}, nil
	default:
		if d.server != nil {
			_, _ = d.server.PublishEvent("channel", "channel.action", map[string]any{
				"channel_id":  channelID,
				"surface_id":  params.SurfaceID,
				"action_id":   params.ActionID,
				"sender_id":   params.SenderID,
				"form_values": params.FormValues,
				"params":      params.Params,
			})
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Action received"}, nil
	}
}

func (d *Daemon) publishChannelStatusEvent(
	channelID string,
	state channelv1.ConnectionState,
	msg string,
	latencyMs int64,
) {
	if d == nil || d.server == nil || d.draining.Load() {
		return
	}
	ev := rpcv1.ChannelStatusEvent{
		ChannelID:     strings.ToLower(strings.TrimSpace(channelID)),
		State:         string(state),
		StatusMessage: strings.TrimSpace(msg),
		LatencyMs:     latencyMs,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
	}
	_, _ = d.server.PublishEvent("channel", rpcv1.MethodChannelStatusEvent, ev)
}

func (d *Daemon) registerChannelMethods() {
	d.server.Register(rpcv1.MethodChannelList, d.handleChannelList)
	d.server.Register(rpcv1.MethodChannelConfigure, d.handleChannelConfigure)
	d.server.Register(rpcv1.MethodChannelTest, d.handleChannelTest)
	d.server.Register(rpcv1.MethodChannelPairingCreate, d.handleChannelPairingCreate)
	d.server.Register(rpcv1.MethodChannelWatchStart, d.handleChannelWatchStart)
	d.server.Register(rpcv1.MethodChannelWatchStop, d.handleChannelWatchStop)
	d.server.Register(rpcv1.MethodChannelWatchList, d.handleChannelWatchList)
	d.server.Register(methodChannelReplyForward, d.handleChannelReplyForward)
}

func (d *Daemon) handleChannelReplyForward(ctx context.Context, raw json.RawMessage) (any, error) {
	if d.draining.Load() || d.handoffDraining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	params, err := decodeParams[channelReplyForwardParams](raw)
	if err != nil {
		return nil, err
	}
	cid := strings.ToLower(strings.TrimSpace(params.ChannelID))
	if cid == "" || strings.TrimSpace(params.Reply.ExternalThreadID) == "" {
		return nil, invalidParamsErr(errors.New("channel_id and reply.external_thread_id are required"))
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	return rt.host.ReplyChat(ctx, cid, params.Reply)
}

func (d *Daemon) handleChannelList(ctx context.Context, _ json.RawMessage) (any, error) {
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	_, _ = rt.host.LoadManifests(d.cfg.DataDir)
	manifests := rt.host.ListManifests()
	settings := d.loadSettingsForDaemon(ctx)

	watchCounts := make(map[string]int)
	if watches, werr := rt.watch.ListWatches(ctx, ""); werr == nil {
		for _, w := range watches {
			if !w.Paused {
				watchCounts[w.ChannelID]++
			}
		}
	}

	out := make([]rpcv1.ChannelSummary, 0, len(manifests))
	for _, m := range manifests {
		cfg := settings.Channels[m.ID]
		st, _ := rt.host.Status(m.ID)
		state := string(st.State)
		if state == "" {
			state = string(channelv1.StateDisconnected)
		}
		statusMsg := firstNonEmptyStr(st.LastError, st.Details)
		configuredSecrets, _ := rt.secrets.HasKeys(m.ID)
		out = append(out, rpcv1.ChannelSummary{
			ID:                m.ID,
			DisplayName:       m.DisplayName,
			Enabled:           cfg.Enabled,
			State:             state,
			StatusMessage:     statusMsg,
			LatencyMs:         st.LatencyMs,
			Capabilities:      m.Capabilities,
			Limits:            m.Limits,
			ConfigSchema:      m.ConfigSchema,
			Settings:          stripSecretSettings(m.ConfigSchema, cfg.Settings),
			ConfiguredSecrets: configuredSecrets,
			AllowedSenders:    slices.Clone(cfg.AllowedSenders),
			DefaultBotID:      strings.TrimSpace(cfg.DefaultBotID),
			BotSessionMode:    config.NormalizeChannelBotSessionMode(cfg.BotSessionMode),
			ActiveWatches:     watchCounts[m.ID],
		})
	}
	return rpcv1.ChannelListResult{Channels: out}, nil
}

func (d *Daemon) handleChannelConfigure(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.ChannelConfigureParams](raw)
	if err != nil {
		return nil, err
	}
	cid, rt, manifest, err := d.resolveChannelManifest(ctx, params.ChannelID)
	if err != nil {
		return nil, err
	}

	nonEmptySecrets := make(map[string]string)
	copyNonEmptySecrets(nonEmptySecrets, params.Secrets)
	if len(nonEmptySecrets) > 0 {
		if err := rt.secrets.SetAll(cid, nonEmptySecrets); err != nil {
			return nil, err
		}
	}

	cleanSettings := stripSecretSettings(manifest.ConfigSchema, params.Settings)
	if err := updateChannelConfigFile(ctx, d.cfg.DataDir, cid, func(prev config.ChannelConfig) config.ChannelConfig {
		nextSenders := params.AllowedSenders
		if nextSenders == nil {
			nextSenders = prev.AllowedSenders
		}
		nextDefaultBot := prev.DefaultBotID
		if params.DefaultBotID != nil {
			nextDefaultBot = strings.TrimSpace(*params.DefaultBotID)
		}
		nextSessionMode := prev.BotSessionMode
		if strings.TrimSpace(params.BotSessionMode) != "" {
			nextSessionMode = config.NormalizeChannelBotSessionMode(params.BotSessionMode)
		}
		return config.ChannelConfig{
			Enabled:        params.Enabled,
			Settings:       cleanSettings,
			AllowedSenders: nextSenders,
			DefaultBotID:   nextDefaultBot,
			BotSessionMode: nextSessionMode,
		}
	}); err != nil {
		return nil, err
	}

	var allSecrets map[string]string
	if params.Enabled {
		allSecrets, err = rt.secrets.GetChannelSecrets(cid)
		if err != nil && !errors.Is(err, channels.ErrKeystoreUnavailable) {
			return nil, err
		}
	}

	cfgErr := rt.host.Configure(ctx, cid, channelv1.ConfigureParams{
		Enabled:  params.Enabled,
		Settings: cleanSettings,
		Secrets:  allSecrets,
	})
	status, _ := rt.host.Status(cid)
	if cfgErr != nil {
		d.publishChannelStatusEvent(cid, channelv1.StateError, cfgErr.Error(), status.LatencyMs)
		return rpcv1.ChannelConfigureResult{
			OK:      false,
			State:   string(channelv1.StateError),
			Message: cfgErr.Error(),
		}, nil
	}
	msg := firstNonEmptyStr(status.Details, status.LastError)
	d.publishChannelStatusEvent(cid, status.State, msg, status.LatencyMs)
	return rpcv1.ChannelConfigureResult{
		OK:      true,
		State:   string(status.State),
		Message: msg,
	}, nil
}

func (d *Daemon) handleChannelTest(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.ChannelTestParams](raw)
	if err != nil {
		return nil, err
	}
	cid, rt, manifest, err := d.resolveChannelManifest(ctx, params.ChannelID)
	if err != nil {
		return nil, err
	}

	persisted := d.loadSettingsForDaemon(ctx).Channels[cid]
	mergedSettings := make(map[string]any)
	maps.Copy(mergedSettings, stripSecretSettings(manifest.ConfigSchema, persisted.Settings))
	maps.Copy(mergedSettings, stripSecretSettings(manifest.ConfigSchema, params.Settings))

	mergedSecrets := make(map[string]string)
	if storedSecrets, serr := rt.secrets.GetChannelSecrets(cid); serr == nil {
		maps.Copy(mergedSecrets, storedSecrets)
	}
	copyNonEmptySecrets(mergedSecrets, params.Secrets)

	res, err := rt.host.TestConnection(ctx, cid, channelv1.TestParams{
		Settings: mergedSettings,
		Secrets:  mergedSecrets,
	})
	if err != nil {
		return rpcv1.ChannelTestResult{OK: false, Error: err.Error()}, nil
	}
	return rpcv1.ChannelTestResult{
		OK:        res.OK,
		LatencyMs: res.LatencyMs,
		Message:   res.Message,
		Error:     res.Error,
	}, nil
}

func (d *Daemon) handleChannelPairingCreate(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.ChannelPairingCreateParams](raw)
	if err != nil {
		return nil, err
	}
	cid := strings.ToLower(strings.TrimSpace(params.ChannelID))
	if cid == "" {
		return nil, invalidParamsErr(errors.New("channel_id is required"))
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	pc, err := rt.router.GeneratePairingCode(cid, channels.DefaultPairingCodeTTL)
	if err != nil {
		return nil, invalidParamsErr(err)
	}
	return rpcv1.ChannelPairingCreateResult{
		Code:      pc.Code,
		ExpiresAt: pc.ExpiresAt.UTC().Format(time.RFC3339),
	}, nil
}

func (d *Daemon) handleChannelWatchStart(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.ChannelWatchStartParams](raw)
	if err != nil {
		return nil, err
	}
	cid := strings.ToLower(strings.TrimSpace(params.ChannelID))
	srcID := strings.TrimSpace(params.SourceID)
	if cid == "" || srcID == "" {
		return nil, invalidParamsErr(errors.New("channel_id and source_id are required"))
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	threadID := strings.TrimSpace(params.ExternalThreadID)
	if threadID == "" {
		if bindings, berr := rt.store.ListChatBindings(ctx, cid); berr == nil && len(bindings) > 0 {
			threadID = strings.TrimSpace(bindings[0].ExternalThreadID)
		}
	}
	if threadID == "" {
		return nil, invalidParamsErr(errors.New("external_thread_id is required"))
	}
	minIntervalMs := 0
	if params.RefreshSec > 0 {
		minIntervalMs = params.RefreshSec * 1000
	}
	rec, err := rt.watch.Watch(ctx, channels.WatchRequest{
		ChannelID:        cid,
		SourceKind:       params.SourceKind,
		SourceID:         srcID,
		ExternalThreadID: threadID,
		MinIntervalMs:    minIntervalMs,
	})
	if err != nil {
		return nil, err
	}
	return rpcv1.ChannelWatchStartResult{
		WatchID:          rec.SurfaceID,
		ExternalThreadID: rec.ExternalThreadID,
		Active:           !rec.Paused,
	}, nil
}

func (d *Daemon) handleChannelWatchStop(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ChannelWatchStopParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	if wid := strings.TrimSpace(params.WatchID); wid != "" {
		if err := rt.watch.Unwatch(ctx, wid); err != nil {
			if errors.Is(err, channels.ErrNotFound) {
				return rpcv1.ChannelWatchStopResult{OK: true, Stopped: 0}, nil
			}
			return nil, err
		}
		return rpcv1.ChannelWatchStopResult{OK: true, Stopped: 1}, nil
	}

	watches, err := listFilteredWatches(ctx, rt.watch, params.ChannelID, params.SourceKind, params.SourceID)
	if err != nil {
		return nil, err
	}
	stopped := 0
	for _, w := range watches {
		if err := rt.watch.Unwatch(ctx, w.SurfaceID); err == nil {
			stopped++
		}
	}
	return rpcv1.ChannelWatchStopResult{OK: true, Stopped: stopped}, nil
}

func (d *Daemon) handleChannelWatchList(ctx context.Context, raw json.RawMessage) (any, error) {
	var params rpcv1.ChannelWatchListParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return nil, err
	}
	watches, err := listFilteredWatches(ctx, rt.watch, params.ChannelID, params.SourceKind, params.SourceID)
	if err != nil {
		return nil, err
	}
	out := make([]rpcv1.ChannelWatchSummary, 0, len(watches))
	for _, w := range watches {
		refreshSec := w.MinIntervalMs / 1000
		if refreshSec <= 0 {
			refreshSec = int(channels.DefaultWatchInterval / time.Second)
		}
		out = append(out, rpcv1.ChannelWatchSummary{
			WatchID:          w.SurfaceID,
			ChannelID:        w.ChannelID,
			SourceKind:       wireWatchSourceKind(w.SourceKind),
			SourceID:         w.SourceID,
			ExternalThreadID: w.ExternalThreadID,
			RefreshSec:       refreshSec,
			Paused:           w.Paused,
			UpdatedAt:        w.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	return rpcv1.ChannelWatchListResult{Watches: out}, nil
}

func (d *Daemon) resolveChannelManifest(
	ctx context.Context,
	rawChannelID string,
) (string, *channelsRuntime, channelv1.Manifest, error) {
	cid := strings.ToLower(strings.TrimSpace(rawChannelID))
	if cid == "" {
		return "", nil, channelv1.Manifest{}, invalidParamsErr(errors.New("channel_id is required"))
	}
	rt, err := d.ensureChannelsRuntime(ctx)
	if err != nil {
		return "", nil, channelv1.Manifest{}, err
	}
	_, _ = rt.host.LoadManifests(d.cfg.DataDir)
	manifest, ok := findManifestByID(rt.host.ListManifests(), cid)
	if !ok {
		return "", nil, channelv1.Manifest{}, rpcErr(rpcv1.CodeNotFound, channels.ErrChannelNotFound.Error())
	}
	return cid, rt, manifest, nil
}

func copyNonEmptySecrets(dst, src map[string]string) {
	for k, v := range src {
		if tk := strings.TrimSpace(k); tk != "" && strings.TrimSpace(v) != "" {
			dst[tk] = v
		}
	}
}

func listFilteredWatches(
	ctx context.Context,
	watch *channels.WatchManager,
	channelID, sourceKind, sourceID string,
) ([]channels.SurfaceRecord, error) {
	watches, err := watch.ListWatches(ctx, channelID)
	if err != nil {
		return nil, err
	}
	wantKind := canonicalWatchKindFilter(sourceKind)
	wantSrc := strings.TrimSpace(sourceID)
	out := make([]channels.SurfaceRecord, 0, len(watches))
	for _, w := range watches {
		if wantKind != "" && canonicalWatchKindFilter(w.SourceKind) != wantKind {
			continue
		}
		if wantSrc != "" && w.SourceID != wantSrc {
			continue
		}
		out = append(out, w)
	}
	return out, nil
}

func findManifestByID(list []channelv1.Manifest, id string) (channelv1.Manifest, bool) {
	for _, m := range list {
		if m.ID == id {
			return m, true
		}
	}
	return channelv1.Manifest{}, false
}

func stripSecretSettings(schema []channelv1.ConfigField, settings map[string]any) map[string]any {
	if len(settings) == 0 {
		return nil
	}
	secretKeys := make(map[string]struct{})
	for _, f := range schema {
		if f.Type == channelv1.ConfigFieldSecret {
			secretKeys[f.Key] = struct{}{}
		}
	}
	out := make(map[string]any, len(settings))
	for k, v := range settings {
		if _, isSecret := secretKeys[k]; isSecret {
			continue
		}
		out[k] = v
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func canonicalWatchKindFilter(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return ""
	case "widget":
		return "widget"
	case "adhoc", "custom":
		return "custom"
	default:
		return "board"
	}
}

func wireWatchSourceKind(stored string) string {
	if strings.EqualFold(strings.TrimSpace(stored), "custom") {
		return "adhoc"
	}
	return stored
}

func newChannelShortID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(b[:])
}
