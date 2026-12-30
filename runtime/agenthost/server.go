package agenthost

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	defaultGraceDuration = 45 * time.Second
	defaultIdleDuration  = 30 * time.Second
	defaultMaxRingEvents = 2048
	defaultMaxRingBytes  = 8 << 20
	idleMaxRingEvents    = 64
	idleMaxRingBytes     = 512 << 10
	maxAttachInlineBytes = 2 << 20
	defaultNotifyQueue   = 4096
	serverCallTimeout    = 5 * time.Minute
)

// AdapterFactory resolves a provider name into an adapters.Adapter implementation.
type AdapterFactory func(provider string) (adapters.Adapter, error)

// ReloadHook runs on agent.reload_config and returns loaded item count or an error.
type ReloadHook struct {
	Name string
	Fn   func(ctx context.Context) (int, error)
}

type ServerConfig struct {
	Version        string
	BinaryHash     string
	Endpoint       ipc.Endpoint
	GraceTimeout   time.Duration
	IdleTimeout    time.Duration
	CallTimeout    time.Duration
	MaxRingEvents  int
	MaxRingBytes   int
	AdapterFactory AdapterFactory
	ReloadHooks    []ReloadHook
	OnIdleExit     func()
}

type ringItem struct {
	seq     uint64
	rawJSON []byte
	bytes   int
}

type pooledEventEncoder struct {
	buf *bytes.Buffer
	enc *json.Encoder
}

var agentEventEncPool = sync.Pool{
	New: func() any {
		b := bytes.NewBuffer(make([]byte, 0, 1024))
		return &pooledEventEncoder{buf: b, enc: json.NewEncoder(b)}
	},
}

func encodeEventAndMetaInto(ev adapters.SessionEvent, meta *UsageWireMeta) (*pooledEventEncoder, []byte, []byte, error) {
	pe := agentEventEncPool.Get().(*pooledEventEncoder)
	pe.buf.Reset()
	if err := pe.enc.Encode(ev); err != nil {
		putEventEncoder(pe)
		return nil, nil, nil, err
	}
	evLen := pe.buf.Len()
	if evLen > 0 && pe.buf.Bytes()[evLen-1] == '\n' {
		evLen--
	}
	metaStart := pe.buf.Len()
	metaLen := 0
	if meta != nil {
		if err := pe.enc.Encode(meta); err == nil {
			end := pe.buf.Len()
			if end > metaStart && pe.buf.Bytes()[end-1] == '\n' {
				end--
			}
			metaLen = end - metaStart
		}
	}
	raw := pe.buf.Bytes()
	var metaSlice []byte
	if metaLen > 0 {
		metaSlice = raw[metaStart : metaStart+metaLen]
	}
	return pe, raw[:evLen], metaSlice, nil
}

func putEventEncoder(pe *pooledEventEncoder) {
	if pe != nil && pe.buf != nil && pe.buf.Cap() <= 1<<20 {
		pe.buf.Reset()
		agentEventEncPool.Put(pe)
	}
}

func buildAttachResultRawJSON(hdr attachResultHeader, hs *hostedSession, firstMatch, endMatch, rawTotal int) (rpcv1.RawJSONResult, error) {
	hdrBytes, err := json.Marshal(hdr)
	if err != nil {
		return nil, err
	}
	if firstMatch < 0 || endMatch <= firstMatch {
		return rpcv1.RawJSONResult(hdrBytes), nil
	}
	out := make([]byte, 0, len(hdrBytes)+12+rawTotal)
	out = append(out, hdrBytes[:len(hdrBytes)-1]...)
	out = append(out, `,"events":[`...)
	for i := firstMatch; i < endMatch; i++ {
		if i > firstMatch {
			out = append(out, ',')
		}
		out = append(out, hs.ringAtLocked(i).rawJSON...)
	}
	out = append(out, ']', '}')
	return rpcv1.RawJSONResult(out), nil
}

type attachResultHeader struct {
	HostedID          string                    `json:"hosted_id"`
	SessionKey        string                    `json:"session_key"`
	Provider          string                    `json:"provider"`
	ProviderSessionID string                    `json:"provider_session_id,omitempty"`
	LastSeq           uint64                    `json:"last_seq"`
	OldestSeq         uint64                    `json:"oldest_seq,omitempty"`
	Busy              bool                      `json:"busy"`
	RingTruncated     bool                      `json:"ring_truncated,omitempty"`
	HasMore           bool                      `json:"has_more,omitempty"`
	NextAfterSeq      uint64                    `json:"next_after_seq,omitempty"`
	PendingInbound    []adapters.InboundRequest `json:"pending_inbound,omitempty"`
	Capabilities      SessionCapabilities       `json:"capabilities"`
	ProtocolVersion   int                       `json:"protocol_version"`
	BinaryHash        string                    `json:"binary_hash,omitempty"`
}

func buildBufferedEventJSON(seq uint64, evJSON, metaJSON []byte) []byte {
	need := 24 + len(evJSON)
	if len(metaJSON) > 0 {
		need += 14 + len(metaJSON)
	}
	out := make([]byte, 0, need)
	out = append(out, `{"seq":`...)
	out = strconv.AppendUint(out, seq, 10)
	out = append(out, `,"event":`...)
	out = append(out, evJSON...)
	if len(metaJSON) > 0 {
		out = append(out, `,"usage_meta":`...)
		out = append(out, metaJSON...)
	}
	out = append(out, '}')
	return out
}

func buildLiveEventNotificationFrame(quotedID, bufferedJSON []byte) []byte {
	const prefix = `{"jsonrpc":"2.0","method":"agent.event","params":{"hosted_id":`
	out := make([]byte, 0, len(prefix)+len(quotedID)+1+len(bufferedJSON)+2)
	out = append(out, prefix...)
	out = append(out, quotedID...)
	out = append(out, ',')
	out = append(out, bufferedJSON[1:]...)
	out = append(out, '}', '\n')
	return out
}

type inboundResult struct {
	decision adapters.InboundDecision
	err      error
}

type pendingInboundItem struct {
	order uint64
	req   adapters.InboundRequest
	ch    chan inboundResult
	done  sync.Once
}

func (p *pendingInboundItem) resolve(res inboundResult) bool {
	resolved := false
	p.done.Do(func() {
		resolved = true
		p.ch <- res
		close(p.ch)
	})
	return resolved
}

type hostedSession struct {
	id             string
	quotedID       []byte
	sessionKey     string
	provider       string
	mcpFingerprint string
	createdAt      string
	session        adapters.LiveSession
	capabilities   SessionCapabilities
	sessionCtx     context.Context
	sessionStop    context.CancelFunc

	mu                sync.Mutex
	providerSessionID string
	currentModel      string
	currentEffort     string
	planMode          bool
	turnActive        bool
	compacting        bool
	sendInFlight      int
	lost              bool
	closed            bool
	closeReason       string

	nextSeq       uint64
	ring          []ringItem
	ringHead      int
	ringLen       int
	ringBytes     int
	ringTruncated bool

	inboundOrder   uint64
	pendingInbound map[string]*pendingInboundItem
	attached       map[*ipc.Conn]uint64
	graceTimer     *time.Timer
	graceGen       uint64
}

func (hs *hostedSession) isBusyLocked() bool {
	return hs.turnActive || hs.compacting || hs.sendInFlight > 0 || len(hs.pendingInbound) > 0
}

func (hs *hostedSession) oldestSeqLocked() uint64 {
	if hs.ringLen == 0 {
		return 0
	}
	return hs.ring[hs.ringHead].seq
}

func (hs *hostedSession) ringAtLocked(i int) ringItem {
	return hs.ring[(hs.ringHead+i)%len(hs.ring)]
}

func (hs *hostedSession) popRingHeadLocked() {
	hs.ringBytes -= hs.ring[hs.ringHead].bytes
	hs.ring[hs.ringHead] = ringItem{}
	hs.ringHead++
	if hs.ringHead == len(hs.ring) {
		hs.ringHead = 0
	}
	hs.ringLen--
	hs.ringTruncated = true
}

func (hs *hostedSession) pushRingLocked(item ringItem, maxEvents, maxBytes int) {
	if maxEvents <= 0 {
		maxEvents = 1
	}
	if hs.ringLen == len(hs.ring) {
		if len(hs.ring) < maxEvents {
			newCap := len(hs.ring) * 2
			if newCap < 16 {
				newCap = 16
			}
			if newCap > maxEvents {
				newCap = maxEvents
			}
			grown := make([]ringItem, newCap)
			if hs.ringLen > 0 {
				first := min(hs.ringLen, len(hs.ring)-hs.ringHead)
				copy(grown, hs.ring[hs.ringHead:hs.ringHead+first])
				if rem := hs.ringLen - first; rem > 0 {
					copy(grown[first:], hs.ring[:rem])
				}
			}
			hs.ring = grown
			hs.ringHead = 0
		} else {
			hs.popRingHeadLocked()
		}
	}
	tail := (hs.ringHead + hs.ringLen) % len(hs.ring)
	hs.ring[tail] = item
	hs.ringLen++
	hs.ringBytes += item.bytes
	hs.trimRingLocked(maxEvents, maxBytes, false)
}

func (hs *hostedSession) summaryLocked(ep ipc.Endpoint) SessionSummary {
	return SessionSummary{
		HostedID:          hs.id,
		SessionKey:        hs.sessionKey,
		Provider:          hs.provider,
		ProviderSessionID: hs.providerSessionID,
		LastSeq:           hs.nextSeq,
		Busy:              hs.isBusyLocked(),
		AttachedClients:   len(hs.attached),
		PendingInbound:    len(hs.pendingInbound),
		MCPFingerprint:    hs.mcpFingerprint,
		Capabilities:      hs.capabilities,
		Endpoint:          ep,
		CreatedAt:         hs.createdAt,
	}
}

func (hs *hostedSession) snapshotPendingInboundLocked() []adapters.InboundRequest {
	if len(hs.pendingInbound) == 0 {
		return nil
	}
	items := make([]*pendingInboundItem, 0, len(hs.pendingInbound))
	for _, it := range hs.pendingInbound {
		items = append(items, it)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].order < items[j].order })
	out := make([]adapters.InboundRequest, len(items))
	for i, it := range items {
		out[i] = it.req
	}
	return out
}

type keyedOpenLock struct {
	mu   sync.Mutex
	refs int
}

// Server hosts live chat CLI adapter sessions over local JSON-RPC 2.0 IPC.
type Server struct {
	cfg       ServerConfig
	rpc       *ipc.Server
	mu        sync.Mutex
	sessions  map[string]*hostedSession
	byKey     map[string]string
	openLocks map[string]*keyedOpenLock
	connIndex map[*ipc.Conn]map[string]struct{}
	hooks     []ReloadHook
	idleTimer *time.Timer
	idleGen   uint64
	closed    atomic.Bool
}

// NewServer constructs an agent host Server with ring replay and grace-timeout reaping.
func NewServer(cfg ServerConfig) *Server {
	if cfg.GraceTimeout == 0 {
		cfg.GraceTimeout = defaultGraceDuration
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = defaultIdleDuration
	}
	if cfg.MaxRingEvents <= 0 {
		cfg.MaxRingEvents = defaultMaxRingEvents
	}
	if cfg.MaxRingBytes <= 0 {
		cfg.MaxRingBytes = defaultMaxRingBytes
	}
	s := &Server{
		cfg:       cfg,
		sessions:  make(map[string]*hostedSession),
		byKey:     make(map[string]string),
		openLocks: make(map[string]*keyedOpenLock),
		connIndex: make(map[*ipc.Conn]map[string]struct{}),
		hooks:     append([]ReloadHook(nil), cfg.ReloadHooks...),
	}
	callTimeout := cfg.CallTimeout
	if callTimeout <= 0 {
		callTimeout = serverCallTimeout
	}
	s.rpc = ipc.NewServer(ipc.ServerConfig{
		ServerName: "neowarp-agent",
		Version:    cfg.Version,
		BinaryHash: cfg.BinaryHash,
		Features: []string{
			FeatureDetachV1,
			FeatureRingReplayV1,
			FeatureWarmIdleV1,
			FeatureReloadV1,
		},
		MaxMessageBytes:    rpcv1.MaxControlMessageBytes,
		MaxConcurrentCalls: rpcv1.MaxConcurrentRequests,
		DefaultCallTimeout: callTimeout,
		NotifyQueueSize:    defaultNotifyQueue,
		OnDisconnect:       s.onConnDisconnect,
	})
	s.rpc.Register(MethodOpen, s.handleOpen)
	s.rpc.Register(MethodAttach, s.handleAttach)
	s.rpc.Register(MethodDetach, s.handleDetach)
	s.rpc.RegisterWithTimeout(MethodSend, ipc.NoCallTimeout, s.handleSend)
	s.rpc.Register(MethodInterrupt, s.handleInterrupt)
	s.rpc.RegisterWithTimeout(MethodCompact, ipc.NoCallTimeout, s.handleCompact)
	s.rpc.Register(MethodSetModel, s.handleSetModel)
	s.rpc.Register(MethodSetMode, s.handleSetMode)
	s.rpc.Register(MethodSetPlanMode, s.handleSetPlanMode)
	s.rpc.Register(MethodSetReasoning, s.handleSetReasoning)
	s.rpc.Register(MethodSetTitle, s.handleSetTitle)
	s.rpc.Register(MethodRespondInbound, s.handleRespondInbound)
	s.rpc.Register(MethodListCommands, s.handleListCommands)
	s.rpc.Register(MethodListModels, s.handleListModels)
	s.rpc.Register(MethodRevert, s.handleRevert)
	s.rpc.Register(MethodClose, s.handleClose)
	s.rpc.Register(MethodList, s.handleList)
	s.rpc.Register(MethodStatus, s.handleStatus)
	s.rpc.Register(MethodReloadConfig, s.handleReloadConfig)
	s.rpc.Register(MethodShutdown, s.handleShutdown)
	s.scheduleIdleExit()
	return s
}

func (s *Server) IPCServer() *ipc.Server { return s.rpc }

// RegisterReloadHook adds an optional hook invoked by agent.reload_config.
func (s *Server) RegisterReloadHook(name string, fn func(ctx context.Context) (int, error)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	s.hooks = append(s.hooks, ReloadHook{Name: strings.TrimSpace(name), Fn: fn})
	s.mu.Unlock()
}

// Close tears down all hosted sessions and stops all active IPC connections.
func (s *Server) Close() {
	if !s.closed.CompareAndSwap(false, true) {
		return
	}
	s.mu.Lock()
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	all := make([]*hostedSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		all = append(all, hs)
	}
	clear(s.sessions)
	clear(s.byKey)
	clear(s.connIndex)
	s.mu.Unlock()

	for _, hs := range all {
		s.closeHostedSession(hs, "server_closed")
	}
	s.rpc.CloseConnections()
}

func (s *Server) newHostedID() string {
	var raw [8]byte
	_, _ = rand.Read(raw[:])
	return "agt-" + hex.EncodeToString(raw[:])
}

func (s *Server) acquireOpenLock(key string) func() {
	s.mu.Lock()
	entry := s.openLocks[key]
	if entry == nil {
		entry = &keyedOpenLock{}
		s.openLocks[key] = entry
	}
	entry.refs++
	s.mu.Unlock()

	entry.mu.Lock()
	return func() {
		entry.mu.Unlock()
		s.mu.Lock()
		entry.refs--
		if entry.refs == 0 && s.openLocks[key] == entry {
			delete(s.openLocks, key)
		}
		s.mu.Unlock()
	}
}

func canonicalProvider(provider string) string {
	p := strings.ToLower(strings.TrimSpace(provider))
	switch p {
	case "":
		return "codex"
	case "agy":
		return "antigravity"
	default:
		return p
	}
}

func detectCapabilities(live adapters.LiveSession) SessionCapabilities {
	if live == nil {
		return SessionCapabilities{}
	}
	_, isLister := live.(adapters.CommandLister)
	_, isModelLister := live.(adapters.ModelLister)
	_, isCompactor := live.(adapters.Compactor)
	_, isReverter := live.(Reverter)
	_, isMode := live.(ModeSetter)
	_, isPlan := live.(PlanModeSetter)
	_, isReason := live.(ReasoningSetter)
	_, isTitle := live.(adapters.TitleSetter)
	return SessionCapabilities{
		CommandLister:   isLister,
		ModelLister:     isModelLister,
		Compactor:       isCompactor,
		Reverter:        isReverter,
		ModeSetter:      isMode,
		PlanModeSetter:  isPlan,
		ReasoningSetter: isReason,
		TitleSetter:     isTitle,
	}
}

func wrapAdapterError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	if errors.Is(err, adapters.ErrSessionRestoreFailed) {
		return &rpcv1.Error{
			Code:    rpcv1.CodeInvalidStateTransition,
			Message: err.Error(),
			Data:    marshalErrorData(errKindSessionRestoreFailed),
		}
	}
	if errors.Is(err, adapters.ErrTransportClosed) {
		return &rpcv1.Error{
			Code:    rpcv1.CodePluginUnavailable,
			Message: err.Error(),
			Data:    marshalErrorData(errKindTransportClosed),
		}
	}
	if errors.Is(err, adapters.ErrTitleSyncUnsupported) {
		return &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: err.Error(),
			Data:    marshalErrorData(errKindTitleSyncUnsupported),
		}
	}
	return &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: err.Error()}
}

func (s *Server) handleOpen(ctx context.Context, raw json.RawMessage) (any, error) {
	var p OpenParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
	}
	if s.closed.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: "agent host closing"}
	}
	if s.cfg.AdapterFactory == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: "adapter factory not configured"}
	}
	provider := canonicalProvider(p.Provider)
	key := strings.TrimSpace(p.SessionKey)

	if key != "" {
		unlock := s.acquireOpenLock(key)
		defer unlock()
	}

	wantMCPFP := adapters.MCPServersFingerprint(p.Config.MCPServers)
	if key != "" && !p.ForceNew {
		s.mu.Lock()
		existingID := s.byKey[key]
		existing := s.sessions[existingID]
		s.mu.Unlock()
		if existing != nil {
			existing.mu.Lock()
			usable := !existing.closed && !existing.lost && existing.provider == provider
			busy := existing.isBusyLocked()
			mcpChanged := existing.mcpFingerprint != wantMCPFP
			if usable && (busy || !mcpChanged) {
				res := OpenResult{
					HostedID:          existing.id,
					SessionKey:        existing.sessionKey,
					Provider:          existing.provider,
					ProviderSessionID: existing.providerSessionID,
					LastSeq:           existing.nextSeq,
					Busy:              busy,
					Reused:            true,
					MCPFingerprint:    existing.mcpFingerprint,
					Capabilities:      existing.capabilities,
					ProtocolVersion:   ProtocolVersion,
					BinaryHash:        s.cfg.BinaryHash,
				}
				attachedCount := len(existing.attached)
				existing.mu.Unlock()
				if attachedCount == 0 {
					s.armGraceTimer(existing)
				}
				return res, nil
			}
			existing.mu.Unlock()
			if usable && !busy && mcpChanged {
				s.removeAndCloseSession(existing.id, "mcp_changed")
			}
		}
	}

	adp, err := s.cfg.AdapterFactory(provider)
	if err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}

	sessCtx, sessStop := context.WithCancel(context.Background())
	hostedID := s.newHostedID()
	quotedID, _ := json.Marshal(hostedID)
	hs := &hostedSession{
		id:                hostedID,
		quotedID:          quotedID,
		sessionKey:        key,
		provider:          provider,
		mcpFingerprint:    wantMCPFP,
		createdAt:         time.Now().UTC().Format(time.RFC3339Nano),
		sessionCtx:        sessCtx,
		sessionStop:       sessStop,
		providerSessionID: strings.TrimSpace(p.Config.SessionID),
		currentModel:      strings.TrimSpace(p.Config.Model),
		currentEffort:     strings.TrimSpace(p.Config.Effort),
		planMode:          p.Config.PlanMode,
		pendingInbound:    make(map[string]*pendingInboundItem),
		attached:          make(map[*ipc.Conn]uint64),
	}

	adpCfg := p.Config.ToAdapterConfig()
	adpCfg.OnEvent = func(ev adapters.SessionEvent) {
		s.onAdapterEvent(hs, ev)
	}
	adpCfg.OnInboundRequest = func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
		return s.onAdapterInbound(reqCtx, hs, req)
	}

	openCtx, cancelOpen := context.WithCancel(sessCtx)
	origStop := sessStop
	hs.sessionStop = func() {
		cancelOpen()
		origStop()
	}
	stopOpenLink := context.AfterFunc(ctx, cancelOpen)
	live, err := adp.Open(openCtx, adpCfg)
	if !stopOpenLink() && ctx.Err() != nil {
		if live != nil {
			_ = live.Close(context.Background())
		}
		hs.sessionStop()
		return nil, &rpcv1.Error{Code: rpcv1.CodeCancelled, Message: ctx.Err().Error()}
	}
	if err != nil {
		hs.sessionStop()
		return nil, wrapAdapterError(err)
	}

	hs.session = live
	hs.capabilities = detectCapabilities(live)
	if pid := strings.TrimSpace(live.SessionID()); pid != "" {
		hs.mu.Lock()
		hs.providerSessionID = pid
		hs.mu.Unlock()
	}

	var replaced *hostedSession
	s.mu.Lock()
	if s.closed.Load() {
		s.mu.Unlock()
		hs.sessionStop()
		_ = live.Close(context.Background())
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: "agent host closing"}
	}
	s.cancelIdleTimerLocked()
	if key != "" {
		if oldID, exists := s.byKey[key]; exists && oldID != hostedID {
			if old := s.sessions[oldID]; old != nil && p.ForceNew {
				replaced = old
				delete(s.sessions, oldID)
				for conn, set := range s.connIndex {
					delete(set, oldID)
					if len(set) == 0 {
						delete(s.connIndex, conn)
					}
				}
			}
		}
		s.byKey[key] = hostedID
	}
	s.sessions[hostedID] = hs
	s.mu.Unlock()

	if replaced != nil {
		s.closeHostedSession(replaced, "replaced")
	}

	s.armGraceTimer(hs)

	hs.mu.Lock()
	res := OpenResult{
		HostedID:          hs.id,
		SessionKey:        hs.sessionKey,
		Provider:          hs.provider,
		ProviderSessionID: hs.providerSessionID,
		LastSeq:           hs.nextSeq,
		Busy:              hs.isBusyLocked(),
		Reused:            false,
		Capabilities:      hs.capabilities,
		ProtocolVersion:   ProtocolVersion,
		BinaryHash:        s.cfg.BinaryHash,
	}
	hs.mu.Unlock()
	return res, nil
}

func estimateEventBytes(ev adapters.SessionEvent) int {
	n := 256 + len(ev.SessionID) + len(ev.TurnID) + len(ev.ItemID) +
		len(ev.ProducerAgentID) + len(ev.ProducerParentRef) + len(ev.ToolName) +
		len(ev.Delta) + len(ev.RawInput) + len(ev.RawOutput) + len(ev.StopReason) +
		len(ev.FilePath) + len(ev.DiffPatch) + len(ev.Detail) + len(ev.NoticeLevel)
	for _, st := range ev.Plan {
		n += len(st.Content) + len(st.Status) + len(st.Priority) + 16
	}
	for _, cmd := range ev.Commands {
		n += len(cmd.Name) + len(cmd.Description) + len(cmd.Source) + len(cmd.ArgumentHint) + 16
	}
	for _, rm := range ev.ReplayMessages {
		n += len(rm.ID) + len(rm.Role) + 24
		for _, blk := range rm.Blocks {
			n += len(blk.Type) + len(blk.Text) + len(blk.CallID) + len(blk.ToolName) +
				len(blk.RawInput) + len(blk.Output) + len(blk.FilePath) + len(blk.DiffPatch) + 32
		}
	}
	return n
}

func (hs *hostedSession) trimRingLocked(maxEvents, maxBytes int, shrink bool) {
	if maxEvents <= 0 {
		maxEvents = 1
	}
	for hs.ringLen > maxEvents || (hs.ringLen > 1 && hs.ringBytes > maxBytes) {
		hs.popRingHeadLocked()
	}
	if hs.ringLen == 0 {
		hs.ringHead = 0
		if shrink && len(hs.ring) > maxEvents*2 {
			hs.ring = nil
		}
		return
	}
	if shrink && len(hs.ring) > max(hs.ringLen*2, maxEvents) {
		newCap := max(hs.ringLen, min(maxEvents, 16))
		if newCap > maxEvents {
			newCap = maxEvents
		}
		compacted := make([]ringItem, newCap)
		first := min(hs.ringLen, len(hs.ring)-hs.ringHead)
		copy(compacted, hs.ring[hs.ringHead:hs.ringHead+first])
		if rem := hs.ringLen - first; rem > 0 {
			copy(compacted[first:], hs.ring[:rem])
		}
		hs.ring = compacted
		hs.ringHead = 0
	}
}

func (s *Server) compactIdleRingLocked(hs *hostedSession) {
	if hs.isBusyLocked() || len(hs.attached) == 0 {
		return
	}
	hs.trimRingLocked(
		min(s.cfg.MaxRingEvents, idleMaxRingEvents),
		min(s.cfg.MaxRingBytes, idleMaxRingBytes),
		true,
	)
}

func (s *Server) onAdapterEvent(hs *hostedSession, ev adapters.SessionEvent) {
	meta := extractUsageMeta(ev)
	pe, evJSON, metaJSON, encErr := encodeEventAndMetaInto(ev, meta)
	if encErr != nil {
		return
	}
	sz := max(estimateEventBytes(ev), len(evJSON)+len(metaJSON)+64)

	hs.mu.Lock()
	if hs.closed || (hs.lost && ev.Kind != adapters.EventSessionLost) {
		hs.mu.Unlock()
		putEventEncoder(pe)
		return
	}
	wasBusy := hs.isBusyLocked()
	if strings.TrimSpace(ev.SessionID) != "" {
		hs.providerSessionID = strings.TrimSpace(ev.SessionID)
	}
	switch ev.Kind {
	case adapters.EventTurnStarted:
		if strings.TrimSpace(ev.ProducerAgentID) == "" {
			hs.turnActive = true
		}
	case adapters.EventTurnCompleted:
		if strings.TrimSpace(ev.ProducerAgentID) == "" {
			hs.turnActive = false
		}
	case adapters.EventCompactionStart:
		hs.compacting = true
	case adapters.EventCompaction:
		hs.compacting = false
	case adapters.EventSessionLost:
		hs.turnActive = false
		hs.compacting = false
		hs.lost = true
	}

	hs.nextSeq++
	seq := hs.nextSeq
	rawJSON := buildBufferedEventJSON(seq, evJSON, metaJSON)
	putEventEncoder(pe)
	hs.pushRingLocked(ringItem{seq: seq, rawJSON: rawJSON, bytes: sz}, s.cfg.MaxRingEvents, s.cfg.MaxRingBytes)
	if !hs.isBusyLocked() && len(hs.attached) > 0 {
		if wasBusy {
			s.compactIdleRingLocked(hs)
		} else {
			hs.trimRingLocked(
				min(s.cfg.MaxRingEvents, idleMaxRingEvents),
				min(s.cfg.MaxRingBytes, idleMaxRingBytes),
				false,
			)
		}
	}

	var targetBuf [4]*ipc.Conn
	targets := targetBuf[:0]
	for conn, minSeq := range hs.attached {
		if seq > minSeq {
			targets = append(targets, conn)
		}
	}
	quotedID := hs.quotedID
	hs.mu.Unlock()

	if len(targets) == 0 {
		return
	}
	if len(targets) == 1 {
		frame, ferr := rpcv1.NewPooledFrame(func(buf *bytes.Buffer) error {
			const prefix = `{"jsonrpc":"2.0","method":"agent.event","params":{"hosted_id":`
			buf.Grow(len(prefix) + len(quotedID) + 1 + len(rawJSON) + 2)
			buf.WriteString(prefix)
			buf.Write(quotedID)
			buf.WriteByte(',')
			buf.Write(rawJSON[1:])
			buf.WriteString("}\n")
			return nil
		}, rpcv1.MaxControlMessageBytes)
		if ferr != nil {
			return
		}
		_ = s.rpc.NotifyConnFrame(targets[0], frame)
		return
	}
	frame := buildLiveEventNotificationFrame(quotedID, rawJSON)
	if len(frame)-1 > rpcv1.MaxControlMessageBytes {
		return
	}
	for _, conn := range targets {
		_ = s.rpc.NotifyConnRaw(conn, frame)
	}
}

func (s *Server) onAdapterInbound(
	reqCtx context.Context,
	hs *hostedSession,
	req adapters.InboundRequest,
) (adapters.InboundDecision, error) {
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		var raw [6]byte
		_, _ = rand.Read(raw[:])
		reqID = "inb-" + hex.EncodeToString(raw[:])
		req.RequestID = reqID
	}

	item := &pendingInboundItem{
		req: req,
		ch:  make(chan inboundResult, 1),
	}

	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		return adapters.InboundDecision{}, adapters.ErrTransportClosed
	}
	hs.inboundOrder++
	item.order = hs.inboundOrder
	hs.pendingInbound[reqID] = item
	targets := make([]*ipc.Conn, 0, len(hs.attached))
	for conn := range hs.attached {
		targets = append(targets, conn)
	}
	hs.mu.Unlock()

	if len(targets) > 0 {
		note := InboundNotification{
			HostedID: hs.id,
			Req:      req,
		}
		if frame, err := s.rpc.EncodeNotification(NotifyInbound, note); err == nil {
			for _, conn := range targets {
				_ = s.rpc.NotifyConnRaw(conn, frame)
			}
		}
	}

	defer func() {
		hs.mu.Lock()
		if hs.pendingInbound[reqID] == item {
			delete(hs.pendingInbound, reqID)
		}
		hs.mu.Unlock()
	}()

	var reqDone <-chan struct{}
	if reqCtx != nil {
		reqDone = reqCtx.Done()
	}

	select {
	case res := <-item.ch:
		return res.decision, res.err
	case <-hs.sessionCtx.Done():
		return adapters.InboundDecision{}, adapters.ErrTransportClosed
	case <-reqDone:
		return adapters.InboundDecision{}, reqCtx.Err()
	}
}

func (s *Server) lookupSession(hostedID string) (*hostedSession, error) {
	clean := strings.TrimSpace(hostedID)
	if clean == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "hosted_id is required"}
	}
	s.mu.Lock()
	hs := s.sessions[clean]
	s.mu.Unlock()
	if hs == nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: fmt.Sprintf("agent session %q not found", clean)}
	}
	return hs, nil
}

func (s *Server) handleAttach(ctx context.Context, raw json.RawMessage) (any, error) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidRequest, Message: "attach requires live IPC connection"}
	}
	var p AttachParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}

	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "agent session closed"}
	}

	startIdx := 0
	if oldest := hs.oldestSeqLocked(); oldest > 0 && p.AfterSeq >= oldest {
		skip := p.AfterSeq - oldest + 1
		if skip < uint64(hs.ringLen) && hs.ringAtLocked(int(skip)).seq == p.AfterSeq+1 {
			startIdx = int(skip)
		}
	}
	firstMatch := -1
	endMatch := 0
	rawTotal := 0
	totalBytes := 0
	hasMore := false
	nextAfter := p.AfterSeq
	for i := startIdx; i < hs.ringLen; i++ {
		it := hs.ringAtLocked(i)
		if it.seq <= p.AfterSeq {
			continue
		}
		if firstMatch >= 0 && totalBytes+it.bytes > maxAttachInlineBytes {
			hasMore = true
			break
		}
		if firstMatch < 0 {
			firstMatch = i
		}
		endMatch = i + 1
		rawTotal += len(it.rawJSON) + 1
		totalBytes += it.bytes
		nextAfter = it.seq
	}

	var pending []adapters.InboundRequest
	if !hasMore {
		pending = hs.snapshotPendingInboundLocked()
		hs.attached[conn] = hs.nextSeq
		if hs.graceTimer != nil {
			hs.graceTimer.Stop()
			hs.graceTimer = nil
		}
	}

	hdr := attachResultHeader{
		HostedID:          hs.id,
		SessionKey:        hs.sessionKey,
		Provider:          hs.provider,
		ProviderSessionID: hs.providerSessionID,
		LastSeq:           hs.nextSeq,
		OldestSeq:         hs.oldestSeqLocked(),
		Busy:              hs.isBusyLocked(),
		RingTruncated:     hs.ringTruncated,
		HasMore:           hasMore,
		NextAfterSeq:      nextAfter,
		PendingInbound:    pending,
		Capabilities:      hs.capabilities,
		ProtocolVersion:   ProtocolVersion,
		BinaryHash:        s.cfg.BinaryHash,
	}
	res, buildErr := buildAttachResultRawJSON(hdr, hs, firstMatch, endMatch, rawTotal)
	if !hasMore {
		s.compactIdleRingLocked(hs)
	}
	hs.mu.Unlock()
	if buildErr != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInternalError, Message: buildErr.Error()}
	}

	if !hasMore {
		s.mu.Lock()
		if _, alive := s.sessions[hs.id]; alive {
			set := s.connIndex[conn]
			if set == nil {
				set = make(map[string]struct{})
				s.connIndex[conn] = set
			}
			set[hs.id] = struct{}{}
		}
		s.mu.Unlock()
	}

	return res, nil
}

func (s *Server) handleDetach(ctx context.Context, raw json.RawMessage) (any, error) {
	conn, ok := ipc.ConnFromContext(ctx)
	if !ok {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidRequest, Message: "detach requires live IPC connection"}
	}
	var p DetachParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	s.detachConnFromSession(conn, strings.TrimSpace(p.HostedID))
	return map[string]bool{"ok": true}, nil
}

func (s *Server) detachConnFromSession(conn *ipc.Conn, hostedID string) {
	if conn == nil || hostedID == "" {
		return
	}
	s.mu.Lock()
	hs := s.sessions[hostedID]
	if set := s.connIndex[conn]; set != nil {
		delete(set, hostedID)
		if len(set) == 0 {
			delete(s.connIndex, conn)
		}
	}
	s.mu.Unlock()
	if hs == nil {
		return
	}
	hs.mu.Lock()
	delete(hs.attached, conn)
	remaining := len(hs.attached)
	closed := hs.closed
	hs.mu.Unlock()
	if remaining == 0 && !closed {
		s.armGraceTimer(hs)
	}
}

func (s *Server) onConnDisconnect(conn *ipc.Conn) {
	s.mu.Lock()
	set := s.connIndex[conn]
	delete(s.connIndex, conn)
	ids := make([]string, 0, len(set))
	for sid := range set {
		ids = append(ids, sid)
	}
	empty := len(s.sessions) == 0
	s.mu.Unlock()
	for _, sid := range ids {
		s.detachConnFromSession(conn, sid)
	}
	if empty {
		s.scheduleIdleExit()
	}
}

func (s *Server) armGraceTimer(hs *hostedSession) {
	if s.cfg.GraceTimeout <= 0 || s.closed.Load() {
		return
	}
	hs.mu.Lock()
	if hs.closed || len(hs.attached) > 0 {
		hs.mu.Unlock()
		return
	}
	if hs.graceTimer != nil {
		hs.graceTimer.Stop()
	}
	hs.graceGen++
	gen := hs.graceGen
	hs.graceTimer = time.AfterFunc(s.cfg.GraceTimeout, func() {
		hs.mu.Lock()
		if hs.closed || hs.graceGen != gen || len(hs.attached) > 0 {
			hs.mu.Unlock()
			return
		}
		hs.graceTimer = nil
		hs.mu.Unlock()
		s.removeAndCloseSession(hs.id, "grace_timeout")
	})
	hs.mu.Unlock()
}

func (s *Server) handleSend(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SendParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}

	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		return nil, &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: "agent session closed"}
	}
	if hs.lost {
		hs.mu.Unlock()
		return nil, wrapAdapterError(adapters.ErrTransportClosed)
	}
	wasTurnActive := hs.turnActive
	wasCompacting := hs.compacting
	hs.sendInFlight++
	hs.mu.Unlock()

	doneCh := make(chan error, 1)
	var callerGone atomic.Bool
	go func() {
		sendErr := hs.session.Send(hs.sessionCtx, p.Request)
		transportBroken := errors.Is(sendErr, adapters.ErrTransportClosed)
		hs.mu.Lock()
		if hs.sendInFlight > 0 {
			hs.sendInFlight--
		}
		if pid := strings.TrimSpace(hs.session.SessionID()); pid != "" {
			hs.providerSessionID = pid
		}
		if transportBroken {
			hs.lost = true
			hs.turnActive = false
			hs.compacting = false
		} else if sendErr != nil && !p.Request.Steer && !p.Request.FollowUp && hs.sendInFlight == 0 && !wasTurnActive {
			hs.turnActive = false
			if !wasCompacting {
				hs.compacting = false
			}
		}
		closed := hs.closed
		lost := hs.lost
		pid := hs.providerSessionID
		if !closed {
			s.compactIdleRingLocked(hs)
		}
		hs.mu.Unlock()

		if transportBroken && !closed {
			s.removeAndCloseSession(hs.id, "transport_closed")
		}
		doneCh <- sendErr
		if sendErr != nil && callerGone.Load() && !closed && !lost {
			s.onAdapterEvent(hs, adapters.SessionEvent{
				Kind:      adapters.EventError,
				SessionID: pid,
				Detail:    sendErr.Error(),
				IsError:   true,
			})
		}
	}()

	select {
	case sendErr := <-doneCh:
		if sendErr != nil {
			return nil, wrapAdapterError(sendErr)
		}
		return map[string]bool{"ok": true}, nil
	case <-ctx.Done():
		callerGone.Store(true)
		return nil, &rpcv1.Error{Code: rpcv1.CodeCancelled, Message: ctx.Err().Error()}
	}
}

func (s *Server) handleInterrupt(ctx context.Context, raw json.RawMessage) (any, error) {
	var p InterruptParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	if err := hs.session.Interrupt(ctx); err != nil {
		return nil, wrapAdapterError(err)
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleCompact(ctx context.Context, raw json.RawMessage) (any, error) {
	var p CompactParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	compactor, ok := hs.session.(adapters.Compactor)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support compaction",
		}
	}

	doneCh := make(chan error, 1)
	go func() {
		doneCh <- compactor.Compact(hs.sessionCtx, p.Instructions)
	}()

	select {
	case cerr := <-doneCh:
		if cerr != nil {
			return nil, wrapAdapterError(cerr)
		}
		return map[string]bool{"ok": true}, nil
	case <-ctx.Done():
		return nil, &rpcv1.Error{Code: rpcv1.CodeCancelled, Message: ctx.Err().Error()}
	}
}

func (s *Server) handleSetModel(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SetModelParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	if err := hs.session.SetModel(ctx, p.Model, p.Effort); err != nil {
		return nil, wrapAdapterError(err)
	}
	hs.mu.Lock()
	hs.currentModel = strings.TrimSpace(p.Model)
	hs.currentEffort = strings.TrimSpace(p.Effort)
	hs.mu.Unlock()
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetMode(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SetModeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	if setter, ok := hs.session.(ModeSetter); ok {
		if err := setter.SetMode(ctx, string(p.Mode)); err != nil {
			return nil, wrapAdapterError(err)
		}
		return map[string]bool{"ok": true}, nil
	}
	if err := hs.session.SetPermissionMode(ctx, p.Mode); err != nil {
		return nil, wrapAdapterError(err)
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetPlanMode(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SetPlanModeParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	setter, ok := hs.session.(PlanModeSetter)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support SetPlanMode",
		}
	}
	if err := setter.SetPlanMode(ctx, p.Enabled); err != nil {
		return nil, wrapAdapterError(err)
	}
	hs.mu.Lock()
	hs.planMode = p.Enabled
	hs.mu.Unlock()
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetReasoning(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SetReasoningParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	if setter, ok := hs.session.(ReasoningSetter); ok {
		if err := setter.SetReasoning(ctx, p.Effort); err != nil {
			return nil, wrapAdapterError(err)
		}
		hs.mu.Lock()
		hs.currentEffort = strings.TrimSpace(p.Effort)
		hs.mu.Unlock()
		return map[string]bool{"ok": true}, nil
	}
	hs.mu.Lock()
	curModel := hs.currentModel
	hs.mu.Unlock()
	if err := hs.session.SetModel(ctx, curModel, p.Effort); err != nil {
		return nil, wrapAdapterError(err)
	}
	hs.mu.Lock()
	hs.currentEffort = strings.TrimSpace(p.Effort)
	hs.mu.Unlock()
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleSetTitle(ctx context.Context, raw json.RawMessage) (any, error) {
	var p SetTitleParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	setter, ok := hs.session.(adapters.TitleSetter)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support SetTitle",
			Data:    marshalErrorData(errKindTitleSyncUnsupported),
		}
	}
	if err := setter.SetTitle(ctx, p.Title); err != nil {
		return nil, wrapAdapterError(err)
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleRespondInbound(_ context.Context, raw json.RawMessage) (any, error) {
	var p RespondInboundParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	reqID := strings.TrimSpace(p.RequestID)
	if reqID == "" {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: "request_id is required"}
	}
	hs.mu.Lock()
	item := hs.pendingInbound[reqID]
	if item != nil {
		delete(hs.pendingInbound, reqID)
	}
	hs.mu.Unlock()
	if item == nil {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeNotFound,
			Message: fmt.Sprintf("inbound request %q not found or already resolved", reqID),
		}
	}
	var respErr error
	if strings.TrimSpace(p.Error) != "" {
		respErr = errors.New(p.Error)
	}
	item.resolve(inboundResult{decision: p.Decision, err: respErr})
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleListCommands(ctx context.Context, raw json.RawMessage) (any, error) {
	var p ListCommandsParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	lister, ok := hs.session.(adapters.CommandLister)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support ListCommands",
		}
	}
	cmds, err := lister.ListCommands(ctx)
	if err != nil {
		return nil, wrapAdapterError(err)
	}
	return ListCommandsResult{Commands: cmds}, nil
}

func (s *Server) handleListModels(ctx context.Context, raw json.RawMessage) (any, error) {
	var p ListModelsParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	lister, ok := hs.session.(adapters.ModelLister)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support ListModels",
		}
	}
	models, err := lister.ListModels(ctx)
	if err != nil {
		return nil, wrapAdapterError(err)
	}
	return ListModelsResult{Models: models}, nil
}

func (s *Server) handleRevert(ctx context.Context, raw json.RawMessage) (any, error) {
	var p RevertParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	hs, err := s.lookupSession(p.HostedID)
	if err != nil {
		return nil, err
	}
	rev, ok := hs.session.(Reverter)
	if !ok {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeUnsupportedCapability,
			Message: "session does not support Revert",
		}
	}
	if err := rev.Revert(ctx, p.TurnID); err != nil {
		return nil, wrapAdapterError(err)
	}
	return map[string]bool{"ok": true}, nil
}

func (s *Server) handleClose(_ context.Context, raw json.RawMessage) (any, error) {
	var p CloseParams
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	}
	s.removeAndCloseSession(strings.TrimSpace(p.HostedID), "closed")
	return map[string]bool{"ok": true}, nil
}

func (s *Server) removeAndCloseSession(hostedID, reason string) {
	if hostedID == "" {
		return
	}
	s.mu.Lock()
	hs := s.sessions[hostedID]
	delete(s.sessions, hostedID)
	if hs != nil && hs.sessionKey != "" && s.byKey[hs.sessionKey] == hostedID {
		delete(s.byKey, hs.sessionKey)
	}
	for conn, set := range s.connIndex {
		delete(set, hostedID)
		if len(set) == 0 {
			delete(s.connIndex, conn)
		}
	}
	empty := len(s.sessions) == 0
	s.mu.Unlock()
	if hs != nil {
		s.closeHostedSession(hs, reason)
	}
	if empty {
		s.scheduleIdleExit()
	}
}

func (s *Server) closeHostedSession(hs *hostedSession, reason string) {
	hs.mu.Lock()
	if hs.closed {
		hs.mu.Unlock()
		return
	}
	hs.closed = true
	hs.closeReason = reason
	if hs.graceTimer != nil {
		hs.graceTimer.Stop()
		hs.graceTimer = nil
	}
	targets := make([]*ipc.Conn, 0, len(hs.attached))
	for conn := range hs.attached {
		targets = append(targets, conn)
	}
	clear(hs.attached)
	pending := make([]*pendingInboundItem, 0, len(hs.pendingInbound))
	for _, it := range hs.pendingInbound {
		pending = append(pending, it)
	}
	clear(hs.pendingInbound)
	clear(hs.ring)
	hs.ring = nil
	hs.ringHead = 0
	hs.ringLen = 0
	hs.ringBytes = 0
	hs.mu.Unlock()

	if hs.sessionStop != nil {
		hs.sessionStop()
	}
	for _, it := range pending {
		it.resolve(inboundResult{err: adapters.ErrTransportClosed})
	}
	if hs.session != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = hs.session.Close(closeCtx)
		cancel()
	}
	if len(targets) > 0 {
		note := ClosedNotification{HostedID: hs.id, Reason: reason}
		if frame, err := s.rpc.EncodeNotification(NotifyClosed, note); err == nil {
			for _, conn := range targets {
				_ = s.rpc.NotifyConnRaw(conn, frame)
			}
		}
	}
}

func (s *Server) handleList(_ context.Context, _ json.RawMessage) (any, error) {
	s.mu.Lock()
	all := make([]*hostedSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		all = append(all, hs)
	}
	s.mu.Unlock()

	out := make([]SessionSummary, 0, len(all))
	for _, hs := range all {
		hs.mu.Lock()
		if !hs.closed && !hs.lost {
			out = append(out, hs.summaryLocked(s.cfg.Endpoint))
		}
		hs.mu.Unlock()
	}
	sort.Slice(out, func(i, j int) bool { return out[i].HostedID < out[j].HostedID })
	return ListResult{
		ProtocolVersion: ProtocolVersion,
		Version:         s.cfg.Version,
		BinaryHash:      s.cfg.BinaryHash,
		Endpoint:        s.cfg.Endpoint,
		Sessions:        out,
	}, nil
}

func (s *Server) handleStatus(_ context.Context, raw json.RawMessage) (any, error) {
	var p StatusParams
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
		}
	}

	s.mu.Lock()
	all := make([]*hostedSession, 0, len(s.sessions))
	for _, hs := range s.sessions {
		all = append(all, hs)
	}
	s.mu.Unlock()

	active := 0
	busy := 0
	var single *SessionSummary
	wantID := strings.TrimSpace(p.HostedID)
	for _, hs := range all {
		hs.mu.Lock()
		if !hs.closed && !hs.lost {
			active++
			if hs.isBusyLocked() {
				busy++
			}
			if wantID != "" && hs.id == wantID {
				sum := hs.summaryLocked(s.cfg.Endpoint)
				single = &sum
			}
		}
		hs.mu.Unlock()
	}
	if wantID != "" && single == nil {
		return nil, &rpcv1.Error{
			Code:    rpcv1.CodeNotFound,
			Message: fmt.Sprintf("agent session %q not found", wantID),
		}
	}
	return StatusResult{
		OK:              true,
		Version:         s.cfg.Version,
		BinaryHash:      s.cfg.BinaryHash,
		ProtocolVersion: ProtocolVersion,
		ActiveSessions:  active,
		BusySessions:    busy,
		AttachedClients: s.rpc.AttachedClients(),
		Endpoint:        s.cfg.Endpoint,
		Session:         single,
	}, nil
}

func (s *Server) handleReloadConfig(ctx context.Context, _ json.RawMessage) (any, error) {
	acpCount, acpErr := acp.ReloadRegistryOverlays()

	s.mu.Lock()
	hooks := append([]ReloadHook(nil), s.hooks...)
	s.mu.Unlock()

	var errMsgs []string
	if acpErr != nil {
		errMsgs = append(errMsgs, acpErr.Error())
	}

	results := make([]ReloadHookResult, 0, len(hooks))
	for _, hk := range hooks {
		if hk.Fn == nil {
			continue
		}
		cnt, err := hk.Fn(ctx)
		hr := ReloadHookResult{Name: hk.Name, Count: cnt, Loaded: err == nil}
		if err != nil {
			hr.Error = err.Error()
			errMsgs = append(errMsgs, fmt.Sprintf("%s: %v", hk.Name, err))
		}
		results = append(results, hr)
	}

	res := ReloadConfigResult{
		OK:          len(errMsgs) == 0,
		ACPOverlays: acpCount,
		Hooks:       results,
	}
	if len(errMsgs) > 0 {
		res.Error = strings.Join(errMsgs, "; ")
	}
	return res, nil
}

func (s *Server) handleShutdown(_ context.Context, raw json.RawMessage) (any, error) {
	var p ShutdownParams
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &p)
	}
	s.mu.Lock()
	active := len(s.sessions)
	s.mu.Unlock()
	if active > 0 && !p.Force {
		return ShutdownResult{Accepted: false, ActiveSessions: active}, nil
	}
	if p.Force {
		time.AfterFunc(25*time.Millisecond, func() {
			s.Close()
			if s.cfg.OnIdleExit != nil {
				s.cfg.OnIdleExit()
			}
		})
		return ShutdownResult{Accepted: true, ActiveSessions: active}, nil
	}
	if s.cfg.OnIdleExit != nil {
		time.AfterFunc(25*time.Millisecond, s.cfg.OnIdleExit)
	}
	return ShutdownResult{Accepted: true, ActiveSessions: active}, nil
}

func (s *Server) cancelIdleTimerLocked() {
	if s.idleTimer != nil {
		s.idleTimer.Stop()
		s.idleTimer = nil
	}
	s.idleGen++
}

func (s *Server) scheduleIdleExit() {
	if s.cfg.IdleTimeout <= 0 || s.cfg.OnIdleExit == nil || s.closed.Load() {
		return
	}
	s.mu.Lock()
	if len(s.sessions) > 0 {
		s.mu.Unlock()
		return
	}
	s.cancelIdleTimerLocked()
	gen := s.idleGen
	s.idleTimer = time.AfterFunc(s.cfg.IdleTimeout, func() {
		s.mu.Lock()
		shouldExit := !s.closed.Load() && s.idleGen == gen && len(s.sessions) == 0
		if shouldExit {
			s.idleTimer = nil
		}
		s.mu.Unlock()
		if shouldExit {
			s.cfg.OnIdleExit()
		}
	})
	s.mu.Unlock()
}
