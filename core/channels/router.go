package channels

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
)

const (
	DefaultPairingCodeTTL  = 5 * time.Minute
	DefaultConfirmTTL      = 60 * time.Second
	DefaultDedupTTL        = 24 * time.Hour
	DefaultActionTimeout   = 1400 * time.Millisecond
	maxPairingCodeAttempts = 5
)

var (
	ErrUnauthorizedSender = errors.New("channels: sender is not in allowed_senders")
	ErrConfirmInvalid     = errors.New("channels: invalid, expired, or mismatched confirmation token")
)

// AllowlistStore manages authorized sender IDs per channel with fail-closed semantics.
type AllowlistStore interface {
	AllowedSenders(channelID string) []string
	AddAllowedSender(ctx context.Context, channelID, senderID string) error
}

// MemoryAllowlist is a thread-safe in-memory AllowlistStore suitable for tests and overlays.
type MemoryAllowlist struct {
	mu      sync.RWMutex
	senders map[string][]string
}

// NewMemoryAllowlist initializes a MemoryAllowlist with optional initial channel allowlists.
func NewMemoryAllowlist(initial map[string][]string) *MemoryAllowlist {
	m := &MemoryAllowlist{senders: make(map[string][]string, len(initial))}
	for cid, list := range initial {
		norm := strings.ToLower(strings.TrimSpace(cid))
		if norm == "" {
			continue
		}
		m.senders[norm] = slices.Clone(list)
	}
	return m
}

// AllowedSenders returns a defensive copy of authorized sender IDs for channelID.
func (a *MemoryAllowlist) AllowedSenders(channelID string) []string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return slices.Clone(a.senders[strings.ToLower(strings.TrimSpace(channelID))])
}

// AddAllowedSender adds senderID to channelID's allowlist if not already present.
func (a *MemoryAllowlist) AddAllowedSender(_ context.Context, channelID, senderID string) error {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	sid := strings.TrimSpace(senderID)
	if cid == "" || sid == "" {
		return errors.New("channels: channel_id and sender_id are required")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !slices.Contains(a.senders[cid], sid) {
		a.senders[cid] = append(a.senders[cid], sid)
	}
	return nil
}

// ChatSessionSummary describes one local NeoWarp chat session for /sessions.
type ChatSessionSummary struct {
	SessionID   string
	Title       string
	WorkspaceID string
	Status      string
}

const (
	BotSessionModePerThread = "per_thread"
	BotSessionModeHome      = "home"
)

func NormalizeBotSessionMode(mode string) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case BotSessionModeHome:
		return BotSessionModeHome
	default:
		return BotSessionModePerThread
	}
}

// BotSummary describes one NeoWarp Bot available for channel binding and /bots.
type BotSummary struct {
	ID     string
	Slug   string
	Name   string
	Agent  string
	Paused bool
}

// BotSessionRequest asks the daemon to resolve or create a Bot chat session for a channel thread.
type BotSessionRequest struct {
	ChannelID         string
	ExternalThreadID  string
	BotRef            string
	SessionMode       string
	ExistingSessionID string
	ForceNew          bool
}

// BotSessionResult returns the canonical Bot identity and chat session bound to a channel thread.
type BotSessionResult struct {
	BotID       string
	BotSlug     string
	BotName     string
	SessionID   string
	WorkspaceID string
}

// BotBridge connects the channel Router to NeoWarp's Bot service.
type BotBridge interface {
	ListBots(ctx context.Context) ([]BotSummary, error)
	EnsureBotSession(ctx context.Context, req BotSessionRequest) (BotSessionResult, error)
}

// ChannelBindingConfig provides persisted per-channel default Bot bindings and session modes.
type ChannelBindingConfig interface {
	DefaultBotBinding(channelID string) (botID string, sessionMode string)
}

// ChatBindingMeta holds structured Bot override metadata stored in channel_chat_bindings.metadata_json.
type ChatBindingMeta struct {
	BotID            string `json:"bot_id,omitempty"`
	BotSlug          string `json:"bot_slug,omitempty"`
	BotName          string `json:"bot_name,omitempty"`
	BypassDefaultBot bool   `json:"bypass_default_bot,omitempty"`
}

// ParseChatBindingMeta extracts Bot binding fields from channel_chat_bindings.metadata_json.
func ParseChatBindingMeta(raw json.RawMessage) ChatBindingMeta {
	if len(raw) == 0 {
		return ChatBindingMeta{}
	}
	var m ChatBindingMeta
	if err := json.Unmarshal(raw, &m); err != nil {
		return ChatBindingMeta{}
	}
	m.BotID = strings.TrimSpace(m.BotID)
	m.BotSlug = strings.TrimSpace(m.BotSlug)
	m.BotName = strings.TrimSpace(m.BotName)
	return m
}

func mergeChatBindingMeta(raw json.RawMessage, patch func(map[string]any)) json.RawMessage {
	obj := make(map[string]any)
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &obj)
	}
	patch(obj)
	if len(obj) == 0 {
		return json.RawMessage(`{}`)
	}
	b, err := json.Marshal(obj)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return json.RawMessage(b)
}

// ChatForwardRequest forwards an authorized remote chat message to the local chat layer.
type ChatForwardRequest struct {
	ChannelID        string
	ExternalThreadID string
	SenderID         string
	SenderName       string
	ChatSessionID    string
	BotID            string
	Text             string
}

// ChatForwardResult returns the bound chat session ID and optional immediate reply text.
type ChatForwardResult struct {
	ChatSessionID string
	WorkspaceID   string
	ReplyText     string
}

// ApprovalDecisionRequest records an authorized user's approve/deny decision on a remote card.
type ApprovalDecisionRequest struct {
	ChannelID  string
	SenderID   string
	ApprovalID string
	Approve    bool
	Reason     string
}

// ChatBridge connects the channel Router to NeoWarp's chat and approval services.
type ChatBridge interface {
	ListSessions(ctx context.Context) ([]ChatSessionSummary, error)
	SendMessage(ctx context.Context, req ChatForwardRequest) (ChatForwardResult, error)
	ResolveApproval(ctx context.Context, req ApprovalDecisionRequest) error
}

// SessionRunStatus describes live execution status for a bound chat session.
type SessionRunStatus struct {
	SessionID      string
	Running        bool
	ActiveStep     string
	ElapsedSec     int64
	QueueCount     int
	PendingPrompts int
	LastActivityAt time.Time
	Stalled        bool
	StalledSec     int64
}

// ChatSessionInspector is an optional ChatBridge extension for /status and /stop commands.
type ChatSessionInspector interface {
	SessionStatus(ctx context.Context, sessionID string) (SessionRunStatus, error)
	StopSession(ctx context.Context, sessionID string) (stopped bool, err error)
}

// ActionExecutor handles custom or confirmed surface action callbacks.
type ActionExecutor func(ctx context.Context, channelID string, params channelv1.InboundActionParams) (channelv1.InboundActionResult, error)

// PairingCode is a one-time 6-digit code authorizing a sender via /bind <code>.
type PairingCode struct {
	ChannelID      string
	Code           string
	ExpiresAt      time.Time
	FailedAttempts int
}

// RouterOptions configures Router dependencies, security hooks, and timing bounds.
type RouterOptions struct {
	Store            *Store
	Host             *PluginHost
	Watch            *WatchManager
	Allowlist        AllowlistStore
	Chat             ChatBridge
	Bots             BotBridge
	BindingConfig    ChannelBindingConfig
	ActionExecutor   ActionExecutor
	IsHighRiskAction func(actionID string, params map[string]any) bool
	DedupTTL         time.Duration
	ConfirmTTL       time.Duration
	ActionTimeout    time.Duration
	Clock            func() time.Time
}

type pendingConfirm struct {
	channelID  string
	senderID   string
	surfaceID  string
	actionID   string
	planDigest string
	expiresAt  time.Time
}

// Router enforces allowlists, /bind pairing, dedup, generic commands, chat forwarding, and 2-step confirms.
type Router struct {
	store          *Store
	host           *PluginHost
	watch          *WatchManager
	allowlist      AllowlistStore
	chat           ChatBridge
	bots           BotBridge
	bindingCfg     ChannelBindingConfig
	actionExecutor ActionExecutor
	isHighRisk     func(actionID string, params map[string]any) bool
	dedupTTL       time.Duration
	confirmTTL     time.Duration
	actionTimeout  time.Duration
	now            func() time.Time

	mu       sync.Mutex
	pairings map[string]PairingCode
	confirms map[string]pendingConfirm
}

// NewRouter constructs a fail-closed Router with bounded inbound action deadlines.
func NewRouter(opts RouterOptions) *Router {
	timeout := opts.ActionTimeout
	if timeout <= 0 || timeout > DefaultActionTimeout {
		timeout = DefaultActionTimeout
	}
	riskFn := opts.IsHighRiskAction
	if riskFn == nil {
		riskFn = defaultIsHighRiskAction
	}
	return &Router{
		store:          opts.Store,
		host:           opts.Host,
		watch:          opts.Watch,
		allowlist:      opts.Allowlist,
		chat:           opts.Chat,
		bots:           opts.Bots,
		bindingCfg:     opts.BindingConfig,
		actionExecutor: opts.ActionExecutor,
		isHighRisk:     riskFn,
		dedupTTL:       defaultDuration(opts.DedupTTL, DefaultDedupTTL),
		confirmTTL:     defaultDuration(opts.ConfirmTTL, DefaultConfirmTTL),
		actionTimeout:  timeout,
		now:            defaultClock(opts.Clock),
		pairings:       make(map[string]PairingCode),
		confirms:       make(map[string]pendingConfirm),
	}
}

// GeneratePairingCode mints a cryptographically random 6-digit one-time /bind code for channelID.
func (r *Router) GeneratePairingCode(channelID string, ttl time.Duration) (PairingCode, error) {
	cid, err := normalizeChannelKey(channelID)
	if err != nil {
		return PairingCode{}, err
	}
	if ttl <= 0 {
		ttl = DefaultPairingCodeTTL
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return PairingCode{}, err
	}
	pc := PairingCode{
		ChannelID: cid,
		Code:      fmt.Sprintf("%06d", n.Int64()),
		ExpiresAt: r.now().Add(ttl),
	}
	r.mu.Lock()
	r.pairings[cid] = pc
	r.mu.Unlock()
	return pc, nil
}

// HandleInboundMessage deduplicates, authenticates, executes generic commands, or forwards chat.
func (r *Router) HandleInboundMessage(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
) (channelv1.InboundMessageResult, error) {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	text := strings.TrimSpace(params.Text)
	if code, isBind := parseBindCommand(text); isBind {
		isNew, err := r.recordEventIfNew(ctx, cid, params.EventID, "message")
		if err != nil {
			return channelv1.InboundMessageResult{}, err
		}
		if !isNew {
			return channelv1.InboundMessageResult{Accepted: false}, nil
		}
		return r.handleBind(ctx, cid, params, code)
	}
	if !r.isAllowedSender(cid, params.SenderID) {
		return channelv1.InboundMessageResult{
			Accepted: false,
			Error:    ErrUnauthorizedSender.Error(),
		}, nil
	}
	isNew, err := r.recordEventIfNew(ctx, cid, params.EventID, "message")
	if err != nil {
		return channelv1.InboundMessageResult{}, err
	}
	if !isNew {
		return channelv1.InboundMessageResult{Accepted: false}, nil
	}
	if strings.HasPrefix(text, "/") {
		return r.handleCommand(ctx, cid, params, text)
	}
	return r.forwardChat(ctx, cid, params, text)
}

// HandleInboundAction handles card actions with dedup, allowlist checks, 2-step confirms, and <1.5s bound.
func (r *Router) HandleInboundAction(
	ctx context.Context,
	channelID string,
	params channelv1.InboundActionParams,
) (channelv1.InboundActionResult, error) {
	cid := strings.ToLower(strings.TrimSpace(channelID))
	actCtx, cancel := context.WithTimeout(nonNilCtx(ctx), r.actionTimeout)
	defer cancel()

	if !r.isAllowedSender(cid, params.SenderID) {
		return channelv1.InboundActionResult{
			OK:    false,
			Error: ErrUnauthorizedSender.Error(),
		}, nil
	}
	isNew, err := r.recordEventIfNew(actCtx, cid, params.EventID, "action")
	if err != nil {
		return channelv1.InboundActionResult{}, err
	}
	if !isNew {
		return channelv1.InboundActionResult{OK: true, Toast: "Already processed"}, nil
	}

	if r.isHighRisk(params.ActionID, params.Params) {
		token := extractConfirmToken(params.Params)
		if token == "" {
			return r.issueConfirmation(cid, params)
		}
		if err := r.verifyAndConsumeConfirm(cid, params, token); err != nil {
			return channelv1.InboundActionResult{
				OK:    false,
				Error: err.Error(),
			}, nil
		}
	}

	return r.executeActionBounded(actCtx, cid, params)
}

func (r *Router) recordEventIfNew(ctx context.Context, channelID, eventID, kind string) (bool, error) {
	if r.store == nil || strings.TrimSpace(eventID) == "" {
		return true, nil
	}
	return r.store.RecordEventIfNew(ctx, channelID, eventID, kind, r.dedupTTL)
}

// InboundHandlers returns a Host InboundHandlers bundle wired to this Router and WatchManager.
func (r *Router) InboundHandlers() InboundHandlers {
	return InboundHandlers{
		OnInboundMessage: r.HandleInboundMessage,
		OnInboundAction:  r.HandleInboundAction,
		OnCapturePreview: func(ctx context.Context, _ string, req channelv1.CapturePreviewParams) (channelv1.CapturePreviewResult, error) {
			if r.watch == nil {
				return channelv1.CapturePreviewResult{Available: false, Reason: "unavailable"}, nil
			}
			return r.watch.CapturePreview(ctx, req)
		},
	}
}

func (r *Router) handleBind(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
	code string,
) (channelv1.InboundMessageResult, error) {
	senderID := strings.TrimSpace(params.SenderID)
	if senderID == "" || code == "" {
		return channelv1.InboundMessageResult{Accepted: false, Error: "invalid pairing request"}, nil
	}
	if r.allowlist == nil {
		return channelv1.InboundMessageResult{Accepted: false, Error: "pairing unavailable"}, nil
	}
	now := r.now()
	r.mu.Lock()
	pc, ok := r.pairings[channelID]
	matched := ok && now.Before(pc.ExpiresAt) && subtle.ConstantTimeCompare([]byte(pc.Code), []byte(code)) == 1
	if matched {
		delete(r.pairings, channelID)
	} else if ok {
		pc.FailedAttempts++
		if !now.Before(pc.ExpiresAt) || pc.FailedAttempts >= maxPairingCodeAttempts {
			delete(r.pairings, channelID)
		} else {
			r.pairings[channelID] = pc
		}
	}
	r.mu.Unlock()

	if !matched {
		return channelv1.InboundMessageResult{
			Accepted: false,
			Error:    "invalid or expired pairing code",
		}, nil
	}
	if err := r.allowlist.AddAllowedSender(ctx, channelID, senderID); err != nil {
		return channelv1.InboundMessageResult{}, err
	}
	if r.store != nil && strings.TrimSpace(params.ThreadID) != "" {
		var next ChatBinding
		if prev, err := r.store.GetChatBinding(ctx, channelID, params.ThreadID); err == nil {
			next = prev
		}
		next.ChannelID = channelID
		next.ExternalThreadID = params.ThreadID
		next.SenderID = senderID
		_ = r.upsertThreadBinding(ctx, next)
	}
	return channelv1.InboundMessageResult{
		Accepted:  true,
		ReplyText: "Paired successfully. Sender authorized for this channel.",
	}, nil
}

func (r *Router) handleCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
	text string,
) (channelv1.InboundMessageResult, error) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return channelv1.InboundMessageResult{Accepted: false}, nil
	}
	cmd := strings.ToLower(fields[0])
	args := fields[1:]

	switch cmd {
	case "/help":
		return channelv1.InboundMessageResult{
			Accepted: true,
			ReplyText: "Commands:\n" +
				"/bots - list available NeoWarp Bots\n" +
				"/bot [use <slug|id> | clear] - inspect or bind this chat window to a Bot\n" +
				"/new - start a fresh session in this chat window\n" +
				"/boards - list available boards and widgets\n" +
				"/watch <source_id> [board|widget] - start syncing a surface\n" +
				"/unwatch <surface_id> - stop syncing a surface\n" +
				"/status - show channel, bound Bot, session run state, and active surface status\n" +
				"/stop - stop the currently running task in this chat window\n" +
				"/sessions [use <session_id>] - list or bind chat sessions\n" +
				"/help - show this help",
		}, nil

	case "/bots":
		return r.handleBotsCommand(ctx, channelID, params)

	case "/bot":
		return r.handleBotCommand(ctx, channelID, params, args)

	case "/new":
		return r.handleNewCommand(ctx, channelID, params)

	case "/boards":
		if r.watch == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "No board evaluator configured."}, nil
		}
		sources, err := r.watch.ListSources(ctx)
		if err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Failed to list boards: " + err.Error()}, nil
		}
		if len(sources) == 0 {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "No boards or widgets available."}, nil
		}
		var b strings.Builder
		b.WriteString("Available sources:\n")
		for _, s := range sources {
			fmt.Fprintf(&b, "- [%s] %s (%s) status=%s\n", s.SourceKind, s.SourceID, s.Title, s.Status)
		}
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: strings.TrimSpace(b.String())}, nil

	case "/watch":
		if r.watch == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Watch manager unavailable."}, nil
		}
		if len(args) == 0 {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Usage: /watch <source_id> [board|widget]"}, nil
		}
		kind := "board"
		if len(args) >= 2 {
			kind = args[1]
		}
		rec, err := r.watch.Watch(ctx, WatchRequest{
			ChannelID:        channelID,
			SourceKind:       kind,
			SourceID:         args[0],
			ExternalThreadID: params.ThreadID,
		})
		if err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Watch failed: " + err.Error()}, nil
		}
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Watching %s as surface %s.", rec.SourceID, rec.SurfaceID),
		}, nil

	case "/unwatch":
		if r.watch == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Watch manager unavailable."}, nil
		}
		if len(args) == 0 {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Usage: /unwatch <surface_id>"}, nil
		}
		if err := r.verifySurfaceOwnership(ctx, channelID, args[0]); err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Unwatch failed: " + err.Error()}, nil
		}
		if err := r.watch.Unwatch(ctx, args[0]); err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Unwatch failed: " + err.Error()}, nil
		}
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Stopped watching surface %s.", args[0]),
		}, nil

	case "/status":
		return r.handleStatusCommand(ctx, channelID, params)

	case "/stop":
		return r.handleStopCommand(ctx, channelID, params)

	case "/sessions":
		return r.handleSessionsCommand(ctx, channelID, params, args)

	default:
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Unknown command %q. Send /help for available commands.", cmd),
		}, nil
	}
}

func (r *Router) defaultBotBinding(channelID string) (string, string) {
	if r.bindingCfg == nil {
		return "", BotSessionModePerThread
	}
	botID, mode := r.bindingCfg.DefaultBotBinding(channelID)
	return strings.TrimSpace(botID), NormalizeBotSessionMode(mode)
}

func (r *Router) resolveEffectiveBot(ctx context.Context, channelID, threadID string) (
	binding ChatBinding, meta ChatBindingMeta, effectiveRef string, source string, mode string,
) {
	defaultBot, sessionMode := r.defaultBotBinding(channelID)
	if r.store != nil && strings.TrimSpace(threadID) != "" {
		if b, err := r.store.GetChatBinding(ctx, channelID, threadID); err == nil {
			binding = b
			meta = ParseChatBindingMeta(b.Metadata)
		}
	}
	if meta.BotID != "" {
		return binding, meta, meta.BotID, "thread", sessionMode
	}
	if defaultBot != "" && !meta.BypassDefaultBot {
		return binding, meta, defaultBot, "channel", sessionMode
	}
	return binding, meta, "", "", sessionMode
}

func (r *Router) handleBotsCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
) (channelv1.InboundMessageResult, error) {
	if r.bots == nil {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Bot bridge unavailable."}, nil
	}
	list, err := r.bots.ListBots(ctx)
	if err != nil {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Failed to list bots: " + err.Error()}, nil
	}
	if len(list) == 0 {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "No NeoWarp Bots configured."}, nil
	}
	_, _, effectiveRef, _, _ := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
	var b strings.Builder
	b.WriteString("Bots:\n")
	for _, item := range list {
		slug := strings.TrimSpace(item.Slug)
		if slug == "" {
			slug = item.ID
		}
		tags := ""
		if item.Paused {
			tags += " [paused]"
		}
		if effectiveRef != "" && (strings.EqualFold(effectiveRef, item.ID) || strings.EqualFold(effectiveRef, item.Slug)) {
			tags += " [active]"
		}
		fmt.Fprintf(&b, "- %s (%s) agent=%s%s\n", slug, item.Name, item.Agent, tags)
	}
	b.WriteString("Use /bot use <slug> to bind this chat window.")
	return channelv1.InboundMessageResult{Accepted: true, ReplyText: strings.TrimSpace(b.String())}, nil
}

func (r *Router) handleBotCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
	args []string,
) (channelv1.InboundMessageResult, error) {
	if len(args) == 0 {
		binding, meta, effectiveRef, source, mode := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
		if effectiveRef == "" {
			return channelv1.InboundMessageResult{
				Accepted:  true,
				ReplyText: fmt.Sprintf("No Bot bound (mode=%s). Use /bots to list or /bot use <slug> to bind.", mode),
			}, nil
		}
		label := effectiveRef
		if meta.BotName != "" && strings.EqualFold(meta.BotID, effectiveRef) {
			label = formatBotLabel(meta.BotName, meta.BotSlug, effectiveRef)
		}
		sessLine := ""
		if strings.TrimSpace(binding.ChatSessionID) != "" {
			sessLine = " session=" + binding.ChatSessionID
		}
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Bound Bot: %s [%s default, mode=%s]%s", label, source, mode, sessLine),
		}, nil
	}

	sub := strings.ToLower(strings.TrimSpace(args[0]))
	switch sub {
	case "use", "bind":
		if len(args) < 2 || strings.TrimSpace(args[1]) == "" {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Usage: /bot use <slug|id>"}, nil
		}
		if r.bots == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Bot bridge unavailable."}, nil
		}
		binding, _, _, _, mode := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
		res, err := r.bots.EnsureBotSession(ctx, BotSessionRequest{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			BotRef:           strings.TrimSpace(strings.Join(args[1:], " ")),
			SessionMode:      mode,
		})
		if err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Bind bot failed: " + err.Error()}, nil
		}
		if err := r.upsertThreadBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    res.SessionID,
			WorkspaceID:      res.WorkspaceID,
			SenderID:         params.SenderID,
			Metadata:         patchBotMeta(binding.Metadata, res, true),
			CreatedAt:        binding.CreatedAt,
		}); err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Save bot binding failed: " + err.Error()}, nil
		}
		label := formatBotLabel(res.BotName, res.BotSlug, res.BotID)
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Bound this chat window to Bot %s (session %s, mode=%s).", label, res.SessionID, mode),
		}, nil

	case "clear", "unbind", "reset":
		if r.store != nil && strings.TrimSpace(params.ThreadID) != "" {
			if prev, err := r.store.GetChatBinding(ctx, channelID, params.ThreadID); err == nil {
				_ = r.upsertThreadBinding(ctx, ChatBinding{
					ChannelID:        channelID,
					ExternalThreadID: params.ThreadID,
					SenderID:         params.SenderID,
					Metadata:         clearBotMeta(prev.Metadata, false),
					CreatedAt:        prev.CreatedAt,
				})
			}
		}
		defaultBot, _ := r.defaultBotBinding(channelID)
		if defaultBot != "" {
			return channelv1.InboundMessageResult{
				Accepted:  true,
				ReplyText: fmt.Sprintf("Cleared thread Bot override; falling back to channel default Bot %s.", defaultBot),
			}, nil
		}
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: "Cleared thread Bot binding.",
		}, nil

	default:
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Usage: /bot [use <slug|id> | clear]"}, nil
	}
}

func (r *Router) handleNewCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
) (channelv1.InboundMessageResult, error) {
	binding, meta, effectiveRef, _, mode := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
	if effectiveRef != "" {
		if r.bots == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Bot bridge unavailable."}, nil
		}
		res, err := r.bots.EnsureBotSession(ctx, BotSessionRequest{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			BotRef:           effectiveRef,
			SessionMode:      mode,
			ForceNew:         true,
		})
		if err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Start new bot session failed: " + err.Error()}, nil
		}
		nextMeta := binding.Metadata
		if meta.BotID != "" {
			nextMeta = patchBotMeta(binding.Metadata, res, false)
		}
		_ = r.upsertThreadBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    res.SessionID,
			WorkspaceID:      res.WorkspaceID,
			SenderID:         params.SenderID,
			Metadata:         nextMeta,
			CreatedAt:        binding.CreatedAt,
		})
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Started new session %s for Bot %s.", res.SessionID, nonEmptyStr(res.BotName, res.BotID)),
		}, nil
	}
	_ = r.upsertThreadBinding(ctx, ChatBinding{
		ChannelID:        channelID,
		ExternalThreadID: params.ThreadID,
		SenderID:         params.SenderID,
		Metadata:         binding.Metadata,
		CreatedAt:        binding.CreatedAt,
	})
	return channelv1.InboundMessageResult{
		Accepted:  true,
		ReplyText: "Reset chat session. Your next message will start a fresh session.",
	}, nil
}

func (r *Router) handleStatusCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
) (channelv1.InboundMessageResult, error) {
	var b strings.Builder
	if r.host != nil {
		if st, ok := r.host.Status(channelID); ok {
			fmt.Fprintf(&b, "Channel %s: state=%s restarts=%d\n", st.ChannelID, st.State, st.RestartCount)
		}
	}
	binding, meta, effectiveRef, source, mode := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
	if effectiveRef != "" {
		label := nonEmptyStr(meta.BotName, effectiveRef)
		fmt.Fprintf(&b, "Bot binding: %s (%s, mode=%s)\n", label, source, mode)
		if binding.ChatSessionID != "" {
			fmt.Fprintf(&b, "Active session: %s\n", binding.ChatSessionID)
		}
	} else {
		fmt.Fprintf(&b, "Bot binding: none (mode=%s)\n", mode)
		if binding.ChatSessionID != "" {
			fmt.Fprintf(&b, "Active session: %s\n", binding.ChatSessionID)
		}
	}
	if strings.TrimSpace(binding.ChatSessionID) != "" {
		if inspector, ok := r.chat.(ChatSessionInspector); ok {
			if st, serr := inspector.SessionStatus(ctx, binding.ChatSessionID); serr == nil {
				fmt.Fprintf(&b, "Session status: %s\n", formatSessionRunStatus(st, r.now()))
			}
		}
	}
	if r.watch != nil {
		watches, err := r.watch.ListWatches(ctx, channelID)
		if err == nil {
			fmt.Fprintf(&b, "Active watches: %d\n", len(watches))
			for _, w := range watches {
				fmt.Fprintf(&b, "- %s (%s:%s) status=%s rev=%d paused=%v\n",
					w.SurfaceID, w.SourceKind, w.SourceID, w.Status, w.Revision, w.Paused)
			}
		}
	}
	reply := strings.TrimSpace(b.String())
	if reply == "" {
		reply = "Status unavailable."
	}
	return channelv1.InboundMessageResult{Accepted: true, ReplyText: reply}, nil
}

func (r *Router) handleStopCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
) (channelv1.InboundMessageResult, error) {
	inspector, ok := r.chat.(ChatSessionInspector)
	if !ok {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Stop command unavailable."}, nil
	}
	binding, _, _, _, _ := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
	sessionID := strings.TrimSpace(binding.ChatSessionID)
	if sessionID == "" {
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: "No chat session is bound to this window yet.",
		}, nil
	}
	stopped, err := inspector.StopSession(ctx, sessionID)
	if err != nil {
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: "Failed to stop session: " + err.Error(),
		}, nil
	}
	if !stopped {
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Session %s is already idle (nothing running).", sessionID),
		}, nil
	}
	return channelv1.InboundMessageResult{
		Accepted:  true,
		ReplyText: fmt.Sprintf("Stopped running task in session %s.", sessionID),
	}, nil
}

func formatSessionRunStatus(st SessionRunStatus, now time.Time) string {
	state := "idle"
	if st.Running {
		state = "running"
		if st.Stalled && st.StalledSec > 0 {
			state = fmt.Sprintf("running [STALLED %s]", formatCompactSeconds(st.StalledSec))
		}
	}
	var parts []string
	if st.Running && st.ElapsedSec > 0 {
		parts = append(parts, "elapsed "+formatCompactSeconds(st.ElapsedSec))
	}
	if step := strings.TrimSpace(st.ActiveStep); step != "" {
		parts = append(parts, "step="+step)
	}
	if st.PendingPrompts > 0 {
		parts = append(parts, fmt.Sprintf("pending_approvals=%d", st.PendingPrompts))
	}
	parts = append(parts, fmt.Sprintf("queue=%d", max(st.QueueCount, 0)))
	if !st.LastActivityAt.IsZero() {
		ago := int64(now.Sub(st.LastActivityAt).Seconds())
		if ago < 0 {
			ago = 0
		}
		parts = append(parts, "last_activity="+formatCompactSeconds(ago)+" ago")
	}
	return fmt.Sprintf("%s (%s)", state, strings.Join(parts, ", "))
}

func formatCompactSeconds(sec int64) string {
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

func (r *Router) handleSessionsCommand(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
	args []string,
) (channelv1.InboundMessageResult, error) {
	if len(args) >= 2 && strings.EqualFold(args[0], "use") {
		if r.store == nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Session binding store unavailable."}, nil
		}
		targetSession := strings.TrimSpace(args[1])
		var prev ChatBinding
		if b, err := r.store.GetChatBinding(ctx, channelID, params.ThreadID); err == nil {
			prev = b
		}
		if err := r.store.UpsertChatBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    targetSession,
			SenderID:         params.SenderID,
			Metadata:         clearBotMeta(prev.Metadata, true),
			CreatedAt:        prev.CreatedAt,
		}); err != nil {
			return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Bind session failed: " + err.Error()}, nil
		}
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Bound thread to session %s.", targetSession),
		}, nil
	}
	if r.chat == nil {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "Chat bridge unavailable."}, nil
	}
	sessions, err := r.chat.ListSessions(ctx)
	if err != nil {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "List sessions failed: " + err.Error()}, nil
	}
	if len(sessions) == 0 {
		return channelv1.InboundMessageResult{Accepted: true, ReplyText: "No active sessions."}, nil
	}
	var b strings.Builder
	b.WriteString("Sessions:\n")
	for _, s := range sessions {
		fmt.Fprintf(&b, "- %s (%s) status=%s\n", s.SessionID, s.Title, s.Status)
	}
	return channelv1.InboundMessageResult{Accepted: true, ReplyText: strings.TrimSpace(b.String())}, nil
}

func (r *Router) forwardChat(
	ctx context.Context,
	channelID string,
	params channelv1.InboundMessageParams,
	text string,
) (channelv1.InboundMessageResult, error) {
	if r.chat == nil {
		return channelv1.InboundMessageResult{Accepted: false, Error: "chat bridge not configured"}, nil
	}
	binding, meta, effectiveBotRef, _, mode := r.resolveEffectiveBot(ctx, channelID, params.ThreadID)
	sessionID := strings.TrimSpace(binding.ChatSessionID)
	resolvedBotID := ""
	nextMeta := binding.Metadata

	if effectiveBotRef != "" {
		if r.bots == nil {
			return channelv1.InboundMessageResult{
				Accepted:  true,
				ReplyText: "Bound Bot is unavailable: bot bridge not configured.",
			}, nil
		}
		botSess, err := r.bots.EnsureBotSession(ctx, BotSessionRequest{
			ChannelID:         channelID,
			ExternalThreadID:  params.ThreadID,
			BotRef:            effectiveBotRef,
			SessionMode:       mode,
			ExistingSessionID: sessionID,
		})
		if err != nil {
			return channelv1.InboundMessageResult{
				Accepted:  true,
				ReplyText: "Bound Bot unavailable: " + err.Error(),
			}, nil
		}
		sessionID = botSess.SessionID
		resolvedBotID = botSess.BotID
		if meta.BotID != "" {
			nextMeta = patchBotMeta(binding.Metadata, botSess, false)
		}
	}

	res, err := r.chat.SendMessage(ctx, ChatForwardRequest{
		ChannelID:        channelID,
		ExternalThreadID: params.ThreadID,
		SenderID:         params.SenderID,
		SenderName:       params.SenderName,
		ChatSessionID:    sessionID,
		BotID:            resolvedBotID,
		Text:             text,
	})
	if err != nil {
		return channelv1.InboundMessageResult{
			Accepted:  false,
			ReplyText: "Message delivery failed: " + err.Error(),
			Error:     err.Error(),
		}, nil
	}
	if strings.TrimSpace(res.ChatSessionID) != "" {
		_ = r.upsertThreadBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    res.ChatSessionID,
			WorkspaceID:      res.WorkspaceID,
			SenderID:         params.SenderID,
			Metadata:         nextMeta,
			CreatedAt:        binding.CreatedAt,
		})
	}
	return channelv1.InboundMessageResult{
		Accepted:  true,
		ReplyText: res.ReplyText,
	}, nil
}

func (r *Router) upsertThreadBinding(ctx context.Context, b ChatBinding) error {
	if r.store == nil || strings.TrimSpace(b.ExternalThreadID) == "" {
		return nil
	}
	return r.store.UpsertChatBinding(ctx, b)
}

func patchBotMeta(raw json.RawMessage, res BotSessionResult, explicitBind bool) json.RawMessage {
	return mergeChatBindingMeta(raw, func(m map[string]any) {
		if explicitBind {
			delete(m, "bypass_default_bot")
		}
		m["bot_id"] = res.BotID
		if res.BotSlug != "" {
			m["bot_slug"] = res.BotSlug
		} else if explicitBind {
			delete(m, "bot_slug")
		}
		if res.BotName != "" {
			m["bot_name"] = res.BotName
		} else if explicitBind {
			delete(m, "bot_name")
		}
	})
}

func clearBotMeta(raw json.RawMessage, bypassDefault bool) json.RawMessage {
	return mergeChatBindingMeta(raw, func(m map[string]any) {
		delete(m, "bot_id")
		delete(m, "bot_slug")
		delete(m, "bot_name")
		if bypassDefault {
			m["bypass_default_bot"] = true
		} else {
			delete(m, "bypass_default_bot")
		}
	})
}

func formatBotLabel(name, slug, fallback string) string {
	label := name
	if label == "" {
		label = fallback
	}
	if slug != "" {
		return fmt.Sprintf("%s (%s)", label, slug)
	}
	return label
}

func nonEmptyStr(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return strings.TrimSpace(a)
	}
	return strings.TrimSpace(b)
}

func (r *Router) issueConfirmation(
	channelID string,
	params channelv1.InboundActionParams,
) (channelv1.InboundActionResult, error) {
	token, err := newRandomID("cfm")
	if err != nil {
		return channelv1.InboundActionResult{}, err
	}
	digest, err := computeActionPlanDigest(channelID, params)
	if err != nil {
		return channelv1.InboundActionResult{}, err
	}
	now := r.now()
	r.mu.Lock()
	r.purgeExpiredConfirmsLocked(now)
	r.confirms[token] = pendingConfirm{
		channelID:  channelID,
		senderID:   strings.TrimSpace(params.SenderID),
		surfaceID:  strings.TrimSpace(params.SurfaceID),
		actionID:   strings.TrimSpace(params.ActionID),
		planDigest: digest,
		expiresAt:  now.Add(r.confirmTTL),
	}
	r.mu.Unlock()

	return channelv1.InboundActionResult{
		OK:             true,
		Toast:          "Confirmation required",
		NeedsConfirm:   true,
		ConfirmToken:   token,
		ConfirmTitle:   "Confirm High-Risk Action",
		ConfirmMessage: fmt.Sprintf("Confirm executing %q?", params.ActionID),
	}, nil
}

func (r *Router) verifyAndConsumeConfirm(
	channelID string,
	params channelv1.InboundActionParams,
	token string,
) error {
	digest, err := computeActionPlanDigest(channelID, params)
	if err != nil {
		return err
	}
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.purgeExpiredConfirmsLocked(now)
	rec, ok := r.confirms[token]
	if !ok || !now.Before(rec.expiresAt) {
		delete(r.confirms, token)
		return ErrConfirmInvalid
	}
	if rec.channelID != channelID ||
		rec.senderID != strings.TrimSpace(params.SenderID) ||
		rec.surfaceID != strings.TrimSpace(params.SurfaceID) ||
		rec.actionID != strings.TrimSpace(params.ActionID) ||
		rec.planDigest != digest {
		return ErrConfirmInvalid
	}
	delete(r.confirms, token)
	return nil
}

func (r *Router) verifySurfaceOwnership(ctx context.Context, channelID, surfaceID string) error {
	sid := strings.TrimSpace(surfaceID)
	if sid == "" {
		return ErrNotFound
	}
	if r.store == nil {
		return nil
	}
	rec, err := r.store.GetSurface(ctx, sid)
	if err != nil {
		return err
	}
	if !strings.EqualFold(rec.ChannelID, strings.TrimSpace(channelID)) {
		return ErrNotFound
	}
	return nil
}

func (r *Router) executeActionBounded(
	actCtx context.Context,
	channelID string,
	params channelv1.InboundActionParams,
) (channelv1.InboundActionResult, error) {
	switch strings.ToLower(strings.TrimSpace(params.ActionID)) {
	case "surface.refresh":
		if r.watch == nil || strings.TrimSpace(params.SurfaceID) == "" {
			return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
		}
		if err := r.verifySurfaceOwnership(actCtx, channelID, params.SurfaceID); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
		}
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_, _ = r.watch.SyncSurface(bgCtx, params.SurfaceID, true)
		}()
		return channelv1.InboundActionResult{OK: true, Toast: "Refresh queued"}, nil

	case "surface.pause":
		return r.runSurfaceWatchAction(actCtx, channelID, params.SurfaceID, "Surface paused", func() error {
			return r.watch.SetPaused(actCtx, params.SurfaceID, true)
		})

	case "surface.resume":
		return r.runSurfaceWatchAction(actCtx, channelID, params.SurfaceID, "Surface resumed", func() error {
			return r.watch.SetPaused(actCtx, params.SurfaceID, false)
		})

	case "surface.unwatch":
		return r.runSurfaceWatchAction(actCtx, channelID, params.SurfaceID, "Surface unwatched", func() error {
			return r.watch.Unwatch(actCtx, params.SurfaceID)
		})

	case "approval.approve", "approval.deny", "approval.reject":
		if r.chat == nil {
			return channelv1.InboundActionResult{OK: false, Error: "chat bridge unavailable"}, nil
		}
		approvalID, _ := params.Params["approval_id"].(string)
		approvalID = strings.TrimSpace(approvalID)
		if approvalID == "" {
			return channelv1.InboundActionResult{OK: false, Error: "approval_id is required"}, nil
		}
		reason, _ := params.Params["reason"].(string)
		approve := strings.EqualFold(params.ActionID, "approval.approve")
		if err := r.chat.ResolveApproval(actCtx, ApprovalDecisionRequest{
			ChannelID:  channelID,
			SenderID:   params.SenderID,
			ApprovalID: approvalID,
			Approve:    approve,
			Reason:     reason,
		}); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
		}
		if approve {
			return channelv1.InboundActionResult{OK: true, Toast: "Approved"}, nil
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Denied"}, nil
	}

	if r.actionExecutor == nil {
		return channelv1.InboundActionResult{OK: false, Error: "unsupported action: " + params.ActionID}, nil
	}

	type execOutcome struct {
		res channelv1.InboundActionResult
		err error
	}
	ch := make(chan execOutcome, 1)
	go func() {
		bgCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		res, err := r.actionExecutor(bgCtx, channelID, params)
		ch <- execOutcome{res: res, err: err}
	}()

	select {
	case out := <-ch:
		return out.res, out.err
	case <-actCtx.Done():
		return channelv1.InboundActionResult{
			OK:    true,
			Toast: "Action submitted for background execution",
		}, nil
	}
}

func (r *Router) runSurfaceWatchAction(
	actCtx context.Context,
	channelID, surfaceID, toast string,
	fn func() error,
) (channelv1.InboundActionResult, error) {
	if r.watch == nil {
		return channelv1.InboundActionResult{OK: false, Error: "watch manager unavailable"}, nil
	}
	if err := r.verifySurfaceOwnership(actCtx, channelID, surfaceID); err != nil {
		return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
	}
	if err := fn(); err != nil {
		return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
	}
	return channelv1.InboundActionResult{OK: true, Toast: toast}, nil
}

func (r *Router) isAllowedSender(channelID, senderID string) bool {
	sid := strings.TrimSpace(senderID)
	if sid == "" || r.allowlist == nil {
		return false
	}
	allowed := r.allowlist.AllowedSenders(channelID)
	for _, item := range allowed {
		if strings.TrimSpace(item) == sid {
			return true
		}
	}
	return false
}

func (r *Router) purgeExpiredConfirmsLocked(now time.Time) {
	for tok, rec := range r.confirms {
		if !now.Before(rec.expiresAt) {
			delete(r.confirms, tok)
		}
	}
}

func parseBindCommand(text string) (string, bool) {
	fields := strings.Fields(text)
	if len(fields) == 0 || !strings.EqualFold(fields[0], "/bind") {
		return "", false
	}
	if len(fields) < 2 {
		return "", true
	}
	return strings.TrimSpace(fields[1]), true
}

func defaultIsHighRiskAction(actionID string, params map[string]any) bool {
	if params != nil {
		if req, ok := params["requires_confirm"].(bool); ok && req {
			return true
		}
	}
	id := strings.ToLower(strings.TrimSpace(actionID))
	if strings.HasPrefix(id, "risk:") || strings.HasPrefix(id, "confirm:") {
		return true
	}
	switch id {
	case "stop", "kill", "terminate", "delete", "exec", "terminal.send", "experiment.stop", "approval.approve":
		return true
	default:
		return false
	}
}

func extractConfirmToken(params map[string]any) string {
	if params == nil {
		return ""
	}
	tok, _ := params["confirm_token"].(string)
	return strings.TrimSpace(tok)
}

func computeActionPlanDigest(channelID string, params channelv1.InboundActionParams) (string, error) {
	sanitizedParams := make(map[string]any, len(params.Params))
	for k, v := range params.Params {
		if k == "confirm_token" || k == "event_id" || k == "timestamp" {
			continue
		}
		sanitizedParams[k] = v
	}
	raw, err := json.Marshal(struct {
		ChannelID  string         `json:"channel_id"`
		SenderID   string         `json:"sender_id"`
		SurfaceID  string         `json:"surface_id"`
		ActionID   string         `json:"action_id"`
		FormValues map[string]any `json:"form_values,omitempty"`
		Params     map[string]any `json:"params,omitempty"`
	}{
		ChannelID:  channelID,
		SenderID:   strings.TrimSpace(params.SenderID),
		SurfaceID:  strings.TrimSpace(params.SurfaceID),
		ActionID:   strings.TrimSpace(params.ActionID),
		FormValues: params.FormValues,
		Params:     sanitizedParams,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

func nonNilCtx(ctx context.Context) context.Context {
	if ctx != nil {
		return ctx
	}
	return context.Background()
}
