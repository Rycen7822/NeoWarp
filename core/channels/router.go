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

// ChatForwardRequest forwards an authorized remote chat message to the local chat layer.
type ChatForwardRequest struct {
	ChannelID        string
	ExternalThreadID string
	SenderID         string
	SenderName       string
	ChatSessionID    string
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
	clock := opts.Clock
	if clock == nil {
		clock = func() time.Time { return time.Now().UTC() }
	}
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
		actionExecutor: opts.ActionExecutor,
		isHighRisk:     riskFn,
		dedupTTL:       defaultDuration(opts.DedupTTL, DefaultDedupTTL),
		confirmTTL:     defaultDuration(opts.ConfirmTTL, DefaultConfirmTTL),
		actionTimeout:  timeout,
		now:            clock,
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
		if r.store != nil && strings.TrimSpace(params.EventID) != "" {
			isNew, err := r.store.RecordEventIfNew(ctx, cid, params.EventID, "message", r.dedupTTL)
			if err != nil {
				return channelv1.InboundMessageResult{}, err
			}
			if !isNew {
				return channelv1.InboundMessageResult{Accepted: false}, nil
			}
		}
		return r.handleBind(ctx, cid, params, code)
	}
	if !r.isAllowedSender(cid, params.SenderID) {
		return channelv1.InboundMessageResult{
			Accepted: false,
			Error:    ErrUnauthorizedSender.Error(),
		}, nil
	}
	if r.store != nil && strings.TrimSpace(params.EventID) != "" {
		isNew, err := r.store.RecordEventIfNew(ctx, cid, params.EventID, "message", r.dedupTTL)
		if err != nil {
			return channelv1.InboundMessageResult{}, err
		}
		if !isNew {
			return channelv1.InboundMessageResult{Accepted: false}, nil
		}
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
	if r.store != nil && strings.TrimSpace(params.EventID) != "" {
		isNew, err := r.store.RecordEventIfNew(actCtx, cid, params.EventID, "action", r.dedupTTL)
		if err != nil {
			return channelv1.InboundActionResult{}, err
		}
		if !isNew {
			return channelv1.InboundActionResult{OK: true, Toast: "Already processed"}, nil
		}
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
		_ = r.store.UpsertChatBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			SenderID:         senderID,
		})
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
				"/boards - list available boards and widgets\n" +
				"/watch <source_id> [board|widget] - start syncing a surface\n" +
				"/unwatch <surface_id> - stop syncing a surface\n" +
				"/status - show channel and active surface status\n" +
				"/sessions [use <session_id>] - list or bind chat sessions\n" +
				"/help - show this help",
		}, nil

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
		return r.handleStatusCommand(ctx, channelID)

	case "/sessions":
		return r.handleSessionsCommand(ctx, channelID, params, args)

	default:
		return channelv1.InboundMessageResult{
			Accepted:  true,
			ReplyText: fmt.Sprintf("Unknown command %q. Send /help for available commands.", cmd),
		}, nil
	}
}

func (r *Router) handleStatusCommand(ctx context.Context, channelID string) (channelv1.InboundMessageResult, error) {
	var b strings.Builder
	if r.host != nil {
		if st, ok := r.host.Status(channelID); ok {
			fmt.Fprintf(&b, "Channel %s: state=%s restarts=%d\n", st.ChannelID, st.State, st.RestartCount)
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
		if err := r.store.UpsertChatBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    targetSession,
			SenderID:         params.SenderID,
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
	var sessionID string
	if r.store != nil && strings.TrimSpace(params.ThreadID) != "" {
		if b, err := r.store.GetChatBinding(ctx, channelID, params.ThreadID); err == nil {
			sessionID = b.ChatSessionID
		}
	}
	res, err := r.chat.SendMessage(ctx, ChatForwardRequest{
		ChannelID:        channelID,
		ExternalThreadID: params.ThreadID,
		SenderID:         params.SenderID,
		SenderName:       params.SenderName,
		ChatSessionID:    sessionID,
		Text:             text,
	})
	if err != nil {
		return channelv1.InboundMessageResult{Accepted: false, Error: err.Error()}, nil
	}
	if r.store != nil && strings.TrimSpace(params.ThreadID) != "" && strings.TrimSpace(res.ChatSessionID) != "" {
		_ = r.store.UpsertChatBinding(ctx, ChatBinding{
			ChannelID:        channelID,
			ExternalThreadID: params.ThreadID,
			ChatSessionID:    res.ChatSessionID,
			WorkspaceID:      res.WorkspaceID,
			SenderID:         params.SenderID,
		})
	}
	return channelv1.InboundMessageResult{
		Accepted:  true,
		ReplyText: res.ReplyText,
	}, nil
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
		if r.watch == nil {
			return channelv1.InboundActionResult{OK: false, Error: "watch manager unavailable"}, nil
		}
		if err := r.verifySurfaceOwnership(actCtx, channelID, params.SurfaceID); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
		}
		if err := r.watch.SetPaused(actCtx, params.SurfaceID, true); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Surface paused"}, nil

	case "surface.resume":
		if r.watch == nil {
			return channelv1.InboundActionResult{OK: false, Error: "watch manager unavailable"}, nil
		}
		if err := r.verifySurfaceOwnership(actCtx, channelID, params.SurfaceID); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
		}
		if err := r.watch.SetPaused(actCtx, params.SurfaceID, false); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Surface resumed"}, nil

	case "surface.unwatch":
		if r.watch == nil {
			return channelv1.InboundActionResult{OK: false, Error: "watch manager unavailable"}, nil
		}
		if err := r.verifySurfaceOwnership(actCtx, channelID, params.SurfaceID); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: "surface not found"}, nil
		}
		if err := r.watch.Unwatch(actCtx, params.SurfaceID); err != nil {
			return channelv1.InboundActionResult{OK: false, Error: err.Error()}, nil
		}
		return channelv1.InboundActionResult{OK: true, Toast: "Surface unwatched"}, nil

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
