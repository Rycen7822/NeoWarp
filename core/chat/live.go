package chat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/acp"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/agui"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/claude"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/codex"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/extplugin"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/pi"
	"github.com/Rycen7822/NeoWarp/core/chat/attachments"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/core/chat/delivery"
	"github.com/Rycen7822/NeoWarp/core/chat/handoff"
	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

type liveTurnItemKind string

const (
	liveItemReasoning liveTurnItemKind = "reasoning"
	liveItemAssistant liveTurnItemKind = "assistant"
	liveItemTool      liveTurnItemKind = "tool"
)

type liveTextSegment struct {
	itemID            string
	providerItemID    string
	producerAgentID   string
	producerParentRef string
	role              string
	buf               strings.Builder
	startedAt         time.Time
	completedAt       time.Time
	lifecycle         string
	persisted         bool
}

type liveToolState struct {
	itemID            string
	producerAgentID   string
	producerParentRef string
	toolName          string
	rawInput          json.RawMessage
	rawOutput         json.RawMessage
	filePath          string
	diffPatch         string
	hasDiff           bool
	added             int
	removed           int
	exitCode          *int
	isError           bool
	output            strings.Builder
	outputReplaced    bool
	lifecycle         string
	startedAt         time.Time
	completedAt       time.Time
	persisted         bool
}

type liveTurnOrderEntry struct {
	kind    liveTurnItemKind
	itemID  string
	segment *liveTextSegment
	tool    *liveToolState
}

type liveSubagentMeta struct {
	aliasID string
	name    string
}

type liveTurnState struct {
	mu                  sync.Mutex
	toolEmitMu          sync.Mutex
	entry               *liveSessionEntry
	epoch               string
	turnID              string
	userMessageID       string
	dispatchGen         uint64
	clearGen            uint64
	startedAt           time.Time
	turnStartedEmitted  bool
	order               []liveTurnOrderEntry
	activeText          map[string]*liveTextSegment
	tools               map[string]*liveToolState
	subagentMeta        map[string]liveSubagentMeta
	speed               adapters.StreamSpeedTracker
	stepSpeedCalibrated bool
	lastUsage           *adapters.TokenUsage
	compacting          bool
	compactingStartedAt time.Time
	active              bool
	finished            bool
	completed           bool
	stopped             bool
}

type liveSessionEntry struct {
	session                adapters.LiveSession
	remote                 *agenthost.RemoteSession
	staleAgentHost         bool
	mcpDirty               bool
	resetGen               uint64
	providerKind           string
	wslDistro              string
	perm                   adapters.PermissionMode
	model                  string
	effort                 string
	contextWindow          int64
	subagentMetaMu         sync.Mutex
	subagentMeta           map[string]liveSubagentMeta
	instructionsTokens     int64
	lastTotalTokens        int64
	lastUsageJSON          string
	lastPersistedUsage     adapters.TokenUsage
	lastPersistedUsageJSON string
	lastPersistedUsageAt   time.Time
	lastNoticeText         string
	lastNoticeAt           time.Time
	usageSeeded            bool
	freshSession           bool
	firstPromptRecorded    bool
	firstPromptEstTokens   int64
	firstReqBaselineDone   bool
	firstReqToolStarts     int
	firstReqCompletedToolB int64
	usageLedger            sessionUsageLedger
	lastOutputTPS          float64
	lastSpeedKind          string
	lost                   atomic.Bool
}

func (e *liveSessionEntry) resetUsageCache() {
	if e == nil {
		return
	}
	e.contextWindow = 0
	e.instructionsTokens = 0
	e.lastTotalTokens = 0
	e.lastUsageJSON = ""
	e.lastPersistedUsage = adapters.TokenUsage{}
	e.lastPersistedUsageJSON = ""
	e.lastPersistedUsageAt = time.Time{}
	e.usageSeeded = false
	e.firstReqBaselineDone = false
	e.firstReqToolStarts = 0
	e.firstReqCompletedToolB = 0
	e.usageLedger = sessionUsageLedger{}
	e.lastOutputTPS = 0
	e.lastSpeedKind = ""
}

type liveSessionLife struct {
	ctx    context.Context
	cancel context.CancelFunc
}

type liveDispatchInput struct {
	Session        chatjournal.Session
	Epoch          string
	MessageID      string
	Text           string
	Attachments    []rpcv1.ChatAttachmentRef
	PermissionMode delivery.PermissionMode
	Model          string
	Effort         string
	Fast           *bool
	PlanMode       *bool
	Steer          bool
}

type toolPayloadInput struct {
	toolName    string
	rawInput    json.RawMessage
	rawOutput   json.RawMessage
	output      string
	filePath    string
	diffPatch   string
	added       int
	removed     int
	exitCode    *int
	isError     bool
	lifecycle   string
	durationMs  int64
	extRecordID string
}

// CanonicalProvider normalizes a provider kind identifier, defaulting empty values to "codex".
func CanonicalProvider(providerKind string) string {
	kind := strings.ToLower(strings.TrimSpace(providerKind))
	switch kind {
	case "":
		return "codex"
	case "agy":
		return "antigravity"
	default:
		return kind
	}
}

// AgentSupportsApproval reports whether the named chat provider supports interactive approval gates.
func AgentSupportsApproval(agent string) bool {
	if _, ok := extplugin.Lookup(agent); ok {
		return true
	}
	kind := strings.ToLower(strings.TrimSpace(agent))
	if kind == "" {
		return false
	}
	if kind == "agy" {
		kind = "antigravity"
	}
	switch kind {
	case "codex", "claude", "acp", "agui":
		return true
	default:
		_, ok := acp.LookupSpec(kind)
		return ok
	}
}

func (s *Service) liveAdaptersEnabled() bool {
	return s.opts.EnableLiveAdapters || s.opts.AdapterFactory != nil ||
		(s.opts.AgentHost != nil && s.opts.AgentHost.Available())
}

func (s *Service) resolveAdapter(providerKind string) (adapters.Adapter, error) {
	kind := CanonicalProvider(providerKind)
	if s.opts.AdapterFactory != nil {
		return s.opts.AdapterFactory(kind)
	}
	if adp, ok := extplugin.NewAdapter(providerKind); ok {
		return adp, nil
	}
	switch kind {
	case "codex":
		return &codex.Adapter{}, nil
	case "pi":
		return &pi.Adapter{}, nil
	case "claude":
		return &claude.Adapter{}, nil
	case "agui":
		return &agui.Adapter{
			Endpoint:   strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL")),
			AuthHeader: strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER")),
			AuthToken:  strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN")),
		}, nil
	default:
		if _, ok := acp.LookupSpec(kind); ok {
			return &acp.Adapter{Agent: kind}, nil
		}
		return nil, fmt.Errorf("unsupported chat provider %q", providerKind)
	}
}

func (s *Service) effectiveCatalogProbe() catalog.Probe {
	if s.opts.CatalogProbe != nil {
		return s.opts.CatalogProbe
	}
	if !s.liveAdaptersEnabled() {
		return nil
	}
	return catalog.ProbeFunc(func(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
		adp, err := s.resolveAdapter(scope.AgentKind)
		if err != nil {
			return catalog.ProbeResult{}, err
		}
		return adp.ProbeModels(ctx, scope)
	})
}

func (s *Service) startLiveDispatch(in liveDispatchInput) {
	if !s.liveAdaptersEnabled() {
		return
	}
	sessID := in.Session.ID
	dispatchID := s.nextDispatchID.Add(1)
	s.liveMu.Lock()
	if s.isSessionClosedLocked(sessID) {
		s.liveMu.Unlock()
		return
	}
	gen := s.dispatchGen[sessID]
	if s.activeDispatches[sessID] == nil {
		s.activeDispatches[sessID] = make(map[uint64]uint64)
	}
	s.activeDispatches[sessID][dispatchID] = gen
	s.liveMu.Unlock()

	s.liveWG.Add(1)
	go func() {
		defer s.liveWG.Done()
		turn, drainCtx, drainEpoch := s.runLiveDispatch(in, gen)
		s.finishDispatchAndDrain(sessID, dispatchID, gen, turn, drainCtx, drainEpoch)
	}()
}

func (s *Service) unregisterDispatchLocked(sessionID string, dispatchID uint64) {
	if handles := s.activeDispatches[sessionID]; handles != nil {
		delete(handles, dispatchID)
		if len(handles) == 0 {
			delete(s.activeDispatches, sessionID)
		}
	}
}

func (s *Service) unregisterDispatch(sessionID string, dispatchID uint64) {
	s.liveMu.Lock()
	s.unregisterDispatchLocked(sessionID, dispatchID)
	s.liveMu.Unlock()
}

func (s *Service) effectiveOwnerPID() int {
	if s != nil && s.ownerPID > 0 {
		return s.ownerPID
	}
	return os.Getpid()
}

func (s *Service) isProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	if s != nil && s.opts.IsProcessAlive != nil {
		return s.opts.IsProcessAlive(pid)
	}
	return procutil.IsProcessAlive(pid)
}

func (s *Service) isOwnedByAnotherLiveProcess(ctx context.Context, sessionID string) bool {
	if s == nil || s.leases == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	obs, err := s.leases.Observe(ctx, sessionID)
	if err != nil {
		return false
	}
	return obs.OwnerPID > 0 && obs.OwnerPID != s.effectiveOwnerPID() && s.isProcessAlive(obs.OwnerPID)
}

func (s *Service) claimSessionOwnership(ctx context.Context, sessionID, providerSessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.leases == nil || sid == "" || s.isSessionClosed(sid) {
		return
	}
	claimCtx := ctx
	var cancel context.CancelFunc
	if claimCtx == nil || claimCtx.Err() != nil {
		claimCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	myPID := s.effectiveOwnerPID()
	for range 2 {
		obs, err := s.leases.Observe(claimCtx, sid)
		if err != nil || obs.ClaimStatus == "closed" {
			return
		}
		if obs.OwnerPID > 0 && obs.OwnerPID != myPID && s.isProcessAlive(obs.OwnerPID) {
			return
		}
		if obs.ClaimStatus == "active" && obs.OwnerPID == myPID {
			s.liveMu.Lock()
			s.ownerFences[sid] = obs.RuntimeFence
			s.liveMu.Unlock()
			_, _ = s.leases.ProveOwner(claimCtx, sid, obs.RuntimeFence, myPID, s.ownerStartedAt, providerSessionID)
			return
		}
		res, err := s.leases.ReserveOwner(claimCtx, handoff.ReserveRequest{
			SessionID:     sid,
			ExpectedFence: obs.RuntimeFence,
			DeathProven:   true,
		})
		if errors.Is(err, handoff.ErrFenceStale) {
			continue
		}
		if err != nil {
			return
		}
		if _, err := s.leases.ProveOwner(claimCtx, sid, res.Fence, myPID, s.ownerStartedAt, providerSessionID); err == nil {
			s.liveMu.Lock()
			s.ownerFences[sid] = res.Fence
			s.liveMu.Unlock()
		}
		return
	}
}

func (s *Service) hasActiveWorkForSession(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || s.isSessionClosed(sid) {
		return false
	}
	s.liveMu.Lock()
	gen := s.dispatchGen[sid]
	for _, hGen := range s.activeDispatches[sid] {
		if hGen == gen {
			s.liveMu.Unlock()
			return true
		}
	}
	turn := s.liveTurns[sid]
	s.liveMu.Unlock()

	if turn != nil {
		turn.mu.Lock()
		busy := (turn.active && !turn.finished) || turn.compacting
		turn.mu.Unlock()
		if busy {
			return true
		}
	}
	return s.prompts != nil && s.prompts.HasPendingForSession(sid)
}

func (s *Service) maybeReleaseSessionOwnership(ctx context.Context, sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || s.leases == nil || sid == "" || s.hasActiveWorkForSession(sid) {
		return
	}
	s.liveMu.Lock()
	fence, ok := s.ownerFences[sid]
	if ok {
		delete(s.ownerFences, sid)
	}
	s.liveMu.Unlock()
	if !ok {
		return
	}
	relCtx := ctx
	var cancel context.CancelFunc
	if relCtx == nil || relCtx.Err() != nil {
		relCtx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
	}
	_ = s.leases.ReleaseOwner(relCtx, sid, fence, true)
}

func (s *Service) releaseAllOwnedSessions() {
	if s == nil || s.leases == nil {
		return
	}
	s.liveMu.Lock()
	fences := make(map[string]int64, len(s.ownerFences))
	for sid, fence := range s.ownerFences {
		fences[sid] = fence
	}
	clear(s.ownerFences)
	s.liveMu.Unlock()
	if len(fences) == 0 {
		return
	}
	relCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for sid, fence := range fences {
		_ = s.leases.ReleaseOwner(relCtx, sid, fence, true)
	}
}

func (s *Service) finishDispatchAndDrain(
	sessionID string, dispatchID, gen uint64, turn *liveTurnState, drainCtx context.Context, drainEpoch string,
) {
	s.liveMu.Lock()
	completed := turn != nil && turn.completed && s.dispatchGen[sessionID] == gen && !s.isSessionClosedLocked(sessionID)
	if !completed || drainCtx == nil || drainCtx.Err() != nil {
		s.unregisterDispatchLocked(sessionID, dispatchID)
		s.liveMu.Unlock()
		s.maybeReleaseSessionOwnership(context.Background(), sessionID)
		s.maybeRolloverStaleHostedSession(sessionID)
		return
	}
	s.liveMu.Unlock()
	s.tryDrainNextQueuedWithUnregister(drainCtx, sessionID, drainEpoch, dispatchID)
	s.maybeReleaseSessionOwnership(context.Background(), sessionID)
	s.maybeRolloverStaleHostedSession(sessionID)
}

func (s *Service) sessionClearGen(sessionID string) uint64 {
	s.liveMu.Lock()
	gen := s.clearGen[sessionID]
	s.liveMu.Unlock()
	return gen
}

func (s *Service) bumpClearGen(sessionID string) uint64 {
	s.liveMu.Lock()
	s.clearGen[sessionID]++
	gen := s.clearGen[sessionID]
	s.liveMu.Unlock()
	return gen
}

func (s *Service) isDispatchStale(sessionID string, gen uint64) bool {
	s.liveMu.Lock()
	stale := s.dispatchGen[sessionID] != gen || s.isSessionClosedLocked(sessionID)
	s.liveMu.Unlock()
	return stale
}

func (s *Service) hasActiveDispatch(sessionID string) bool {
	s.liveMu.Lock()
	gen := s.dispatchGen[sessionID]
	active := false
	for _, hGen := range s.activeDispatches[sessionID] {
		if hGen == gen {
			active = true
			break
		}
	}
	s.liveMu.Unlock()
	return active
}

func (s *Service) cancelLiveDispatches(sessionID string, cancelColdOpen bool) bool {
	s.liveMu.Lock()
	s.dispatchGen[sessionID]++
	hadActive := len(s.activeDispatches[sessionID]) > 0
	delete(s.activeDispatches, sessionID)
	hadLive := s.liveSessions[sessionID] != nil && s.liveSessions[sessionID].session != nil
	var coldCancel context.CancelFunc
	if cancelColdOpen && !hadLive {
		if life, ok := s.liveSessionLife[sessionID]; ok {
			delete(s.liveSessionLife, sessionID)
			coldCancel = life.cancel
		}
	}
	s.liveMu.Unlock()

	if coldCancel != nil {
		coldCancel()
	}
	return hadActive
}

func (s *Service) isSessionClosedLocked(sessionID string) bool {
	_, closed := s.closedSessions[sessionID]
	return closed
}

func (s *Service) isSessionClosed(sessionID string) bool {
	s.liveMu.Lock()
	closed := s.isSessionClosedLocked(sessionID)
	s.liveMu.Unlock()
	return closed
}

func (s *Service) hasActiveLiveSession(sessionID string) bool {
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	s.liveMu.Unlock()
	return entry != nil && entry.session != nil && !entry.lost.Load()
}

func (s *Service) activeLiveTurnInfo(sessionID string) (string, bool) {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	if turn == nil {
		return "", false
	}
	turn.mu.Lock()
	tid := turn.turnID
	running := turn.active && !turn.finished
	turn.mu.Unlock()
	return tid, running
}

func (s *Service) liveTurnCompactingState(sessionID string) (bool, time.Time) {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	if turn == nil {
		return false, time.Time{}
	}
	turn.mu.Lock()
	comp := turn.compacting
	startedAt := turn.compactingStartedAt
	turn.mu.Unlock()
	if !comp {
		return false, time.Time{}
	}
	return true, startedAt
}

func (s *Service) isLiveTurnCompacting(sessionID string) bool {
	comp, _ := s.liveTurnCompactingState(sessionID)
	return comp
}

func (s *Service) activeLiveTurnUsage(sessionID string) *adapters.TokenUsage {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	if turn == nil {
		return nil
	}
	turn.mu.Lock()
	var out *adapters.TokenUsage
	if turn.active && !turn.finished && turn.lastUsage != nil {
		cp := *turn.lastUsage
		out = &cp
	}
	turn.mu.Unlock()
	return out
}

func isSubagentToolName(name string) bool {
	return adapters.IsSubagentSpawnToolName(name)
}

func (s *Service) activeWorkSnapshot() (activeSessions map[string]struct{}, subagents, pendingPrompts int) {
	if s == nil {
		return nil, 0, 0
	}
	type turnPair struct {
		sid  string
		turn *liveTurnState
	}
	activeSessions = make(map[string]struct{})
	s.liveMu.Lock()
	for sid, handles := range s.activeDispatches {
		if s.isSessionClosedLocked(sid) {
			continue
		}
		gen := s.dispatchGen[sid]
		for _, hGen := range handles {
			if hGen == gen {
				activeSessions[sid] = struct{}{}
				break
			}
		}
	}
	turns := make([]turnPair, 0, len(s.liveTurns))
	for sid, turn := range s.liveTurns {
		if turn != nil && !s.isSessionClosedLocked(sid) {
			turns = append(turns, turnPair{sid: sid, turn: turn})
		}
	}
	s.liveMu.Unlock()

	for _, tp := range turns {
		tp.turn.mu.Lock()
		if (tp.turn.active && !tp.turn.finished) || tp.turn.compacting {
			activeSessions[tp.sid] = struct{}{}
		}
		if !tp.turn.finished {
			runningSubs := make(map[string]struct{})
			for _, ts := range tp.turn.tools {
				if ts == nil || (ts.lifecycle != "" && ts.lifecycle != "running") {
					continue
				}
				if ts.producerAgentID != "" {
					key := ts.producerParentRef
					if key == "" {
						key = ts.producerAgentID
					}
					runningSubs[key] = struct{}{}
				} else if isSubagentToolName(ts.toolName) {
					runningSubs[ts.itemID] = struct{}{}
				}
			}
			for prodID, seg := range tp.turn.activeText {
				if prodID != "" && seg != nil && (seg.lifecycle == "" || seg.lifecycle == "running") {
					key := seg.producerParentRef
					if key == "" {
						key = prodID
					}
					runningSubs[key] = struct{}{}
				}
			}
			subagents += len(runningSubs)
		}
		tp.turn.mu.Unlock()
	}

	if s.prompts != nil {
		pending := s.prompts.ListPending("")
		pendingPrompts = len(pending)
		for _, pr := range pending {
			if sid := strings.TrimSpace(pr.SessionID); sid != "" {
				activeSessions[sid] = struct{}{}
			}
		}
	}
	return activeSessions, subagents, pendingPrompts
}

func (s *Service) ActiveWorkStats() (chatTurns, subagents, pendingPrompts int) {
	sessions, subs, prompts := s.activeWorkSnapshot()
	return len(sessions), subs, prompts
}

func (s *Service) ActiveSessionIDs() []string {
	sessions, _, _ := s.activeWorkSnapshot()
	if len(sessions) == 0 {
		return nil
	}
	out := make([]string, 0, len(sessions))
	for sid := range sessions {
		out = append(out, sid)
	}
	slices.Sort(out)
	return out
}

func buildLiveTurnSnapshotLocked(
	turn *liveTurnState,
	fallbackEpoch, fallbackUsageJSON string,
	planSteps []adapters.PlanStep,
	commands []adapters.SlashCommand,
	pendingPrompts int,
) chatjournal.WireEvent {
	epoch := turn.epoch
	if epoch == "" {
		epoch = fallbackEpoch
	}
	compacting := turn.compacting
	compactingStartedAt := ""
	if compacting && !turn.compactingStartedAt.IsZero() {
		compactingStartedAt = chatjournal.FormatTime(turn.compactingStartedAt)
	}
	usageJSON := fallbackUsageJSON
	if turn.lastUsage != nil {
		if raw, err := json.Marshal(turn.lastUsage); err == nil {
			usageJSON = string(raw)
		}
	}
	var planJSON string
	if len(planSteps) > 0 {
		if raw, err := json.Marshal(planSteps); err == nil {
			planJSON = string(raw)
		}
	}
	var commandsJSON string
	if len(commands) > 0 {
		if raw, err := json.Marshal(commands); err == nil {
			commandsJSON = string(raw)
		}
	}
	items := make([]chatjournal.WireItem, 0, len(turn.order))
	for _, ent := range turn.order {
		if ent.segment != nil {
			seg := ent.segment
			if seg.persisted {
				continue
			}
			text := seg.buf.String()
			if strings.TrimSpace(text) == "" {
				continue
			}
			lc := seg.lifecycle
			if lc == "" {
				lc = "running"
			}
			items = append(items, chatjournal.WireItem{
				ItemID:            seg.itemID,
				Kind:              chatjournal.ItemKindMessage,
				Role:              seg.role,
				ProducerAgentID:   seg.producerAgentID,
				ProducerParentRef: seg.producerParentRef,
				TurnItemID:        turn.turnID,
				LifecycleState:    lc,
				Text:              text,
				CreatedAt:         chatjournal.FormatTime(seg.startedAt),
				UpdatedAt:         chatjournal.FormatTime(seg.completedAt),
			})
			continue
		}
		if ent.tool != nil {
			ts := ent.tool
			if ts.persisted {
				continue
			}
			outText := ts.output.String()
			if outText == "" {
				outText = extractRawOutputText(ts.rawOutput)
			}
			lc := ts.lifecycle
			if lc == "" {
				lc = "running"
			}
			durMs := durationMillis(ts.startedAt, ts.completedAt)
			var exitCode *int
			if ts.exitCode != nil {
				c := *ts.exitCode
				exitCode = &c
			}
			enc := encodeToolPayloadForWire(toolPayloadInput{
				toolName:   ts.toolName,
				rawInput:   ts.rawInput,
				rawOutput:  ts.rawOutput,
				output:     outText,
				filePath:   ts.filePath,
				diffPatch:  ts.diffPatch,
				added:      ts.added,
				removed:    ts.removed,
				exitCode:   exitCode,
				isError:    ts.isError,
				lifecycle:  lc,
				durationMs: durMs,
			})
			items = append(items, buildToolWireItem(toolWireMeta{
				itemID:            ts.itemID,
				turnID:            turn.turnID,
				producerAgentID:   ts.producerAgentID,
				producerParentRef: ts.producerParentRef,
				toolName:          ts.toolName,
				filePath:          ts.filePath,
				added:             ts.added,
				removed:           ts.removed,
				exitCode:          exitCode,
				isError:           ts.isError,
				lifecycle:         lc,
				durationMs:        durMs,
				startedAt:         ts.startedAt,
				completedAt:       ts.completedAt,
			}, enc, true))
		}
	}
	return chatjournal.WireEvent{
		Type:                chatjournal.WireEventSnapshot,
		Epoch:               epoch,
		Items:               items,
		TurnRunning:         turn.active && !turn.finished,
		Compacting:          &compacting,
		CompactingStartedAt: compactingStartedAt,
		PendingPrompts:      pendingPrompts,
		ContextUsageJSON:    usageJSON,
		PlanJSON:            planJSON,
		CommandsJSON:        commandsJSON,
	}
}

func (s *Service) currentLiveTurn(sessionID string) *liveTurnState {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	return turn
}

func (s *Service) getCachedPlanSteps(sessionID string) []adapters.PlanStep {
	s.liveMu.Lock()
	steps := s.sessionPlans[sessionID]
	var out []adapters.PlanStep
	if len(steps) > 0 {
		out = slices.Clone(steps)
	}
	s.liveMu.Unlock()
	return out
}

func (s *Service) getOrCreateSessionLiveCtx(sessionID string) (context.Context, bool) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveCtx == nil || s.liveCtx.Err() != nil || s.isSessionClosedLocked(sessionID) {
		return nil, false
	}
	if life, ok := s.liveSessionLife[sessionID]; ok && life.ctx != nil && life.ctx.Err() == nil {
		return life.ctx, true
	}
	sctx, scancel := context.WithCancel(s.liveCtx)
	s.liveSessionLife[sessionID] = liveSessionLife{ctx: sctx, cancel: scancel}
	return sctx, true
}

func (s *Service) getSessionLiveCtx(sessionID string, entry *liveSessionEntry) context.Context {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	return s.getSessionLiveCtxLocked(sessionID, entry)
}

func (s *Service) getSessionLiveCtxLocked(sessionID string, entry *liveSessionEntry) context.Context {
	if entry == nil || s.liveCtx == nil || s.liveCtx.Err() != nil || s.isSessionClosedLocked(sessionID) {
		return nil
	}
	if s.liveSessions[sessionID] != entry {
		return nil
	}
	life, ok := s.liveSessionLife[sessionID]
	if !ok || life.ctx == nil || life.ctx.Err() != nil {
		return nil
	}
	return life.ctx
}

func (s *Service) acquireLiveEventTarget(
	sessionID, fallbackEpoch string,
	entry *liveSessionEntry,
) (context.Context, *liveTurnState, bool) {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	ctx := s.getSessionLiveCtxLocked(sessionID, entry)
	if ctx == nil {
		return nil, nil, false
	}
	turn := s.liveTurns[sessionID]
	if turn == nil || turn.entry != entry {
		turn = &liveTurnState{
			entry:       entry,
			epoch:       fallbackEpoch,
			turnID:      newChatID("turn"),
			dispatchGen: s.dispatchGen[sessionID],
			clearGen:    s.clearGen[sessionID],
			startedAt:   time.Now().UTC(),
			tools:       make(map[string]*liveToolState),
		}
		s.liveTurns[sessionID] = turn
	}
	return ctx, turn, true
}

func (s *Service) syncLiveSessionPermission(
	ctx context.Context,
	entry *liveSessionEntry,
	wantPerm adapters.PermissionMode,
) {
	if entry == nil || entry.session == nil {
		return
	}
	s.liveMu.Lock()
	prev := entry.perm
	s.liveMu.Unlock()
	if prev == wantPerm {
		return
	}
	if err := entry.session.SetPermissionMode(ctx, wantPerm); err == nil {
		s.liveMu.Lock()
		entry.perm = wantPerm
		s.liveMu.Unlock()
	}
}

func (s *Service) syncLiveSessionModel(
	ctx context.Context,
	entry *liveSessionEntry,
	wantModel, wantEffort string,
) {
	if entry == nil || entry.session == nil {
		return
	}
	wantModel = strings.TrimSpace(wantModel)
	wantEffort = strings.TrimSpace(wantEffort)
	s.liveMu.Lock()
	prevModel := entry.model
	prevEffort := entry.effort
	s.liveMu.Unlock()
	if wantModel == prevModel && wantEffort == prevEffort {
		return
	}
	if err := entry.session.SetModel(ctx, wantModel, wantEffort); err == nil {
		s.liveMu.Lock()
		if wantModel != entry.model {
			entry.contextWindow = 0
		}
		entry.model = wantModel
		entry.effort = wantEffort
		s.liveMu.Unlock()
	}
}

func (s *Service) runLiveDispatch(in liveDispatchInput, gen uint64) (*liveTurnState, context.Context, string) {
	sessID := in.Session.ID
	if s.isDispatchStale(sessID, gen) {
		return nil, nil, ""
	}
	ctx, ok := s.getOrCreateSessionLiveCtx(sessID)
	if !ok {
		return nil, nil, ""
	}
	s.claimSessionOwnership(ctx, sessID, strings.TrimSpace(in.Session.ProviderSessionID))

	live, entry, sessionReplaced, err := s.openOrGetLiveSession(ctx, in, gen)
	if err != nil {
		if ctx.Err() != nil || s.isDispatchStale(sessID, gen) ||
			s.detachingForHotSwap.Load() || errors.Is(err, agenthost.ErrSessionDetached) {
			return nil, nil, ""
		}
		s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			turn := s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, in.MessageID, nil)
			s.recordLiveTurnFailure(ctx, sessID, turn, fmt.Sprintf("start %s adapter failed: %v", in.Session.ProviderKind, err))
			return nil, nil, ""
		}
		return s.currentLiveTurn(sessID), ctx, in.Epoch
	}
	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, ""
	}

	wantPerm := mapDeliveryPermToAdapter(in.Session.ProviderKind, in.PermissionMode)
	s.syncLiveSessionPermission(ctx, entry, wantPerm)
	s.syncLiveSessionModel(ctx, entry, in.Model, in.Effort)
	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, ""
	}

	var turn *liveTurnState
	if in.Steer {
		turn = s.getLiveTurn(sessID, in.Epoch)
	} else {
		turn = s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, in.MessageID, entry)
		s.clearFinishedPlanOnNewTurn(ctx, sessID, in.Epoch, turn.clearGen)
	}

	needsHandoffContext := handoff.NeedsHarnessSwitchContext(in.Session.ProviderHandoffJSON)
	contextInjected := false
	promptText := in.Text
	var handoffPart string
	if !in.Steer && !adapters.IsCompactCommand(in.Text) && (sessionReplaced || needsHandoffContext) {
		if pack, perr := handoff.BuildHarnessSwitchContextPack(ctx, s.db, sessID, in.MessageID); perr == nil {
			contextInjected = true
			if strings.TrimSpace(pack.Text) != "" {
				if adapters.IsSlashCommand(promptText) {
					handoffPart = pack.Text
				} else if strings.TrimSpace(promptText) != "" {
					promptText = pack.Text + "\n\n" + promptText
				} else {
					promptText = pack.Text
				}
			}
		}
	}
	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, ""
	}
	wslDistro := resolveWSLDistro(in.Session.EnvID, "")
	if entry != nil && strings.TrimSpace(entry.wslDistro) != "" {
		wslDistro = strings.TrimSpace(entry.wslDistro)
	}
	reqParts := attachmentsToContentParts(in.Attachments, wslDistro)
	if handoffPart != "" {
		reqParts = append([]adapters.ContentPart{{Type: "text", Text: handoffPart}}, reqParts...)
	}
	promptReq := adapters.PromptRequest{
		Text:     promptText,
		Parts:    reqParts,
		Model:    strings.TrimSpace(in.Model),
		Effort:   strings.TrimSpace(in.Effort),
		Fast:     in.Fast,
		PlanMode: in.PlanMode,
		Steer:    in.Steer,
	}
	s.recordFreshSessionFirstPrompt(entry, promptReq, in.Steer)
	err = live.Send(ctx, promptReq)
	if errors.Is(err, adapters.ErrTransportClosed) && !in.Steer && ctx.Err() == nil && !s.isDispatchStale(sessID, gen) {
		s.evictLiveSessionEntry(sessID, entry, false)
		retryLive, retryEntry, retryReplaced, rerr := s.openOrGetLiveSession(ctx, in, gen)
		if rerr != nil {
			err = rerr
		} else {
			live = retryLive
			entry = retryEntry
			retryDistro := resolveWSLDistro(in.Session.EnvID, "")
			if entry != nil && strings.TrimSpace(entry.wslDistro) != "" {
				retryDistro = strings.TrimSpace(entry.wslDistro)
			}
			if retryDistro != wslDistro {
				promptReq.Parts = attachmentsToContentParts(in.Attachments, retryDistro)
				if handoffPart != "" {
					promptReq.Parts = append([]adapters.ContentPart{{Type: "text", Text: handoffPart}}, promptReq.Parts...)
				}
			}
			if !adapters.IsCompactCommand(in.Text) && (retryReplaced || needsHandoffContext) && !contextInjected {
				if pack, perr := handoff.BuildHarnessSwitchContextPack(ctx, s.db, sessID, in.MessageID); perr == nil {
					contextInjected = true
					if strings.TrimSpace(pack.Text) != "" {
						if adapters.IsSlashCommand(promptReq.Text) {
							promptReq.Parts = append([]adapters.ContentPart{{Type: "text", Text: pack.Text}}, promptReq.Parts...)
						} else if strings.TrimSpace(promptReq.Text) != "" {
							promptReq.Text = pack.Text + "\n\n" + promptReq.Text
						} else {
							promptReq.Text = pack.Text
						}
					}
				}
			}
			s.syncLiveSessionPermission(ctx, entry, wantPerm)
			s.syncLiveSessionModel(ctx, entry, in.Model, in.Effort)
			if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
				return nil, nil, ""
			}
			turn = s.resetLiveTurn(sessID, in.Epoch, "turn-"+in.MessageID, in.MessageID, entry)
			s.recordFreshSessionFirstPrompt(entry, promptReq, in.Steer)
			err = live.Send(ctx, promptReq)
		}
	}
	if err != nil {
		if ctx.Err() != nil || s.isDispatchStale(sessID, gen) ||
			s.detachingForHotSwap.Load() || errors.Is(err, agenthost.ErrSessionDetached) {
			return nil, nil, ""
		}
		s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "rejected")
		if !in.Steer {
			s.recordLiveTurnFailure(ctx, sessID, turn, fmt.Sprintf("send to %s failed: %v", in.Session.ProviderKind, err))
			return nil, nil, ""
		}
		turn.mu.Lock()
		turnEpoch := turn.epoch
		turn.mu.Unlock()
		if turnEpoch == "" {
			turnEpoch = in.Epoch
		}
		return turn, ctx, turnEpoch
	}
	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, ""
	}

	turn.mu.Lock()
	if !turn.finished {
		turn.active = true
	}
	alreadyFinished := turn.finished
	turnEpoch := turn.epoch
	turn.mu.Unlock()

	s.setSubmissionDispatchState(ctx, sessID, in.Epoch, in.MessageID, "accepted")
	if strings.TrimSpace(in.Session.ProviderHandoffJSON) != "" && (!needsHandoffContext || (!in.Steer && contextInjected)) {
		var newProviderSessionID string
		if live != nil {
			newProviderSessionID = strings.TrimSpace(live.SessionID())
		}
		_ = handoff.CommitHarnessSwitch(ctx, s.db, nil, sessID, newProviderSessionID)
	}
	if !in.Steer && !alreadyFinished && entry.lost.Load() && !s.isSessionClosed(sessID) {
		s.recordLiveTurnFailure(ctx, sessID, turn, "agent process exited unexpectedly")
	}
	return turn, ctx, turnEpoch
}

func (s *Service) rejectPendingSubmissions(ctx context.Context, sessionID, epoch, reason string) {
	if s.db == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_submissions
		 SET dispatch_state = 'rejected', not_answered_reason = ?, updated_at = ?
		 WHERE session_id = ? AND (? = '' OR epoch = ?) AND current = 1 AND dispatch_state = 'pending'`,
		reason, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch, epoch,
	)
}

func (s *Service) setSubmissionDispatchState(ctx context.Context, sessionID, epoch, messageID, state string) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || strings.TrimSpace(messageID) == "" {
		return
	}
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_submissions
		 SET dispatch_state = ?, updated_at = ?
		 WHERE session_id = ? AND epoch = ? AND message_id = ? AND current = 1
		   AND EXISTS (
			SELECT 1 FROM chat_sessions s
			WHERE s.id = chat_submissions.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
		   )`,
		state, chatjournal.FormatTime(time.Now().UTC()), sessionID, epoch, messageID,
	)
}

func (s *Service) resetLiveTurn(
	sessionID, epoch, turnID, userMessageID string,
	entry *liveSessionEntry,
) *liveTurnState {
	t := &liveTurnState{
		entry:         entry,
		epoch:         epoch,
		turnID:        turnID,
		userMessageID: strings.TrimSpace(userMessageID),
		startedAt:     time.Now().UTC(),
		tools:         make(map[string]*liveToolState),
	}
	s.liveMu.Lock()
	t.dispatchGen = s.dispatchGen[sessionID]
	t.clearGen = s.clearGen[sessionID]
	s.liveTurns[sessionID] = t
	s.liveMu.Unlock()
	return t
}

func (s *Service) getLiveTurn(sessionID, fallbackEpoch string) *liveTurnState {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if t, ok := s.liveTurns[sessionID]; ok && t != nil {
		return t
	}
	t := &liveTurnState{
		epoch:       fallbackEpoch,
		turnID:      newChatID("turn"),
		dispatchGen: s.dispatchGen[sessionID],
		clearGen:    s.clearGen[sessionID],
		startedAt:   time.Now().UTC(),
		tools:       make(map[string]*liveToolState),
	}
	s.liveTurns[sessionID] = t
	return t
}

func (s *Service) sessionOpenMu(sessionID string) *sync.Mutex {
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	if s.liveOpenLocks == nil {
		s.liveOpenLocks = make(map[string]*sync.Mutex)
	}
	mu := s.liveOpenLocks[sessionID]
	if mu == nil {
		mu = &sync.Mutex{}
		s.liveOpenLocks[sessionID] = mu
	}
	return mu
}

func (s *Service) openOrGetLiveSession(
	ctx context.Context,
	in liveDispatchInput,
	gen uint64,
) (adapters.LiveSession, *liveSessionEntry, bool, error) {
	sessID := in.Session.ID
	wantProvider := CanonicalProvider(in.Session.ProviderKind)
	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, false, context.Canceled
	}

	s.liveMu.Lock()
	existing := s.liveSessions[sessID]
	curResetGen := s.liveResetGen[sessID]
	s.liveMu.Unlock()
	if existing != nil && existing.session != nil && existing.providerKind == wantProvider && existing.resetGen == curResetGen {
		if in.Steer || !s.isHostedEntryStale(existing) {
			return existing.session, existing, false, nil
		}
	}

	openMu := s.sessionOpenMu(sessID)
	openMu.Lock()
	defer openMu.Unlock()

	if ctx.Err() != nil || s.isDispatchStale(sessID, gen) {
		return nil, nil, false, context.Canceled
	}

	var staleToClose adapters.LiveSession
	s.liveMu.Lock()
	existing = s.liveSessions[sessID]
	curResetGen = s.liveResetGen[sessID]
	s.liveMu.Unlock()
	if existing != nil && existing.session != nil {
		if existing.providerKind == wantProvider && existing.resetGen == curResetGen {
			shouldRollover := !in.Steer && (s.isHostedEntryStale(existing) || s.isEntryMCPDirty(existing)) &&
				!s.isLiveTurnOrCompacting(sessID) && s.pendingPromptCount(sessID) == 0
			if !shouldRollover {
				return existing.session, existing, false, nil
			}
		}
		s.liveMu.Lock()
		if s.liveSessions[sessID] == existing {
			staleToClose = existing.session
			delete(s.liveSessions, sessID)
		}
		s.liveMu.Unlock()
	}
	if staleToClose != nil {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = staleToClose.Close(closeCtx)
		cancel()
	}

	useAgentHost := s.opts.AgentHost != nil && s.opts.AgentHost.Available() && s.opts.AdapterFactory == nil
	var adp adapters.Adapter
	if !useAgentHost {
		var err error
		adp, err = s.resolveAdapter(wantProvider)
		if err != nil {
			return nil, nil, false, err
		}
	}
	wslDistro := resolveWSLDistro(in.Session.EnvID, "")
	cwd := strings.TrimSpace(in.Session.WorkspaceDir)
	if cwd == "" && wslDistro == "" {
		cwd = strings.TrimSpace(s.opts.RepoRoot)
	}
	if cwd == "" && wslDistro == "" {
		cwd, _ = os.Getwd()
	}
	initialPerm := mapDeliveryPermToAdapter(wantProvider, in.PermissionMode)
	accountHome := strings.TrimSpace(in.Session.AccountHome)
	var instructions string
	var launchEnv map[string]string
	var skillDirs []string
	ensureCWD := false
	s.liveMu.Lock()
	openResetGen := s.liveResetGen[sessID]
	s.liveMu.Unlock()
	if s.opts.ResolveSessionLaunch != nil {
		ov := s.opts.ResolveSessionLaunch(ctx, in.Session, wantProvider)
		if cleanDistro := strings.TrimSpace(ov.WSLDistro); cleanDistro != "" {
			wslDistro = cleanDistro
		}
		if cleanCWD := strings.TrimSpace(ov.CWD); cleanCWD != "" {
			cwd = cleanCWD
			ensureCWD = ov.EnsureCWD
		}
		if cleanHome := strings.TrimSpace(ov.AccountHome); cleanHome != "" {
			accountHome = cleanHome
		}
		if strings.TrimSpace(ov.Instructions) != "" {
			instructions = ov.Instructions
		}
		if len(ov.Env) > 0 {
			launchEnv = ov.Env
		}
		if len(ov.SkillDirs) > 0 {
			skillDirs = append([]string(nil), ov.SkillDirs...)
		}
	}
	if wslDistro != "" && cwd != "" && !strings.HasPrefix(cwd, "/") && cwd != "~" && !strings.HasPrefix(cwd, "~/") {
		cwd = ""
		ensureCWD = false
	}
	cmd, env := liveSessionEndpointConfig(wantProvider, accountHome)
	if len(launchEnv) > 0 {
		if env == nil {
			env = make(map[string]string, len(launchEnv))
		}
		for k, v := range launchEnv {
			if strings.TrimSpace(k) != "" {
				env[k] = v
			}
		}
	}
	var mcpServers []adapters.MCPServerSpec
	if s.opts.ResolveMCPServers != nil {
		mcpServers = s.opts.ResolveMCPServers(ctx, in.Session, wantProvider)
	}
	projectKey := projectKeyForSession(in.Session)
	entry := &liveSessionEntry{
		resetGen:     openResetGen,
		providerKind: wantProvider,
		wslDistro:    wslDistro,
		perm:         initialPerm,
		model:        strings.TrimSpace(in.Model),
		effort:       strings.TrimSpace(in.Effort),
	}
	savedPID := strings.TrimSpace(in.Session.ProviderSessionID)
	var earlyMu sync.Mutex
	earlyPhase := true
	var earlyEvents []adapters.SessionEvent
	openCfg := adapters.SessionConfig{
		Command:        cmd,
		CWD:            cwd,
		EnsureCWD:      ensureCWD,
		WSLDistro:      wslDistro,
		Env:            env,
		Instructions:   instructions,
		SkillDirs:      skillDirs,
		SessionID:      savedPID,
		AccountHome:    accountHome,
		PermissionMode: initialPerm,
		Model:          strings.TrimSpace(in.Model),
		Effort:         strings.TrimSpace(in.Effort),
		Fast:           in.Fast != nil && *in.Fast,
		PlanMode:       in.PlanMode != nil && *in.PlanMode,
		MCPServers:     mcpServers,
		OnEvent: func(ev adapters.SessionEvent) {
			earlyMu.Lock()
			if earlyPhase {
				earlyEvents = append(earlyEvents, ev)
				earlyMu.Unlock()
				return
			}
			earlyMu.Unlock()
			s.handleLiveAdapterEvent(sessID, in.Epoch, entry, ev)
		},
		OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			return s.handleLiveInboundRequest(reqCtx, sessID, in.Epoch, wantProvider, projectKey, entry, req)
		},
	}
	var (
		live            adapters.LiveSession
		remote          *agenthost.RemoteSession
		err             error
		sessionReplaced bool
	)
	if useAgentHost {
		rs, _, _, oerr := s.opts.AgentHost.OpenOrReattach(ctx, agenthost.OpenOrReattachParams{
			SessionKey: sessID,
			Provider:   wantProvider,
			Config:     openCfg,
		})
		if oerr != nil && savedPID != "" && errors.Is(oerr, adapters.ErrSessionRestoreFailed) &&
			ctx.Err() == nil && !s.isDispatchStale(sessID, gen) {
			earlyMu.Lock()
			earlyEvents = nil
			earlyMu.Unlock()
			openCfg.SessionID = ""
			rs, _, _, oerr = s.opts.AgentHost.OpenOrReattach(ctx, agenthost.OpenOrReattachParams{
				SessionKey: sessID,
				Provider:   wantProvider,
				Config:     openCfg,
				ForceNew:   true,
			})
			if oerr == nil {
				sessionReplaced = true
			}
		}
		if oerr != nil && errors.Is(oerr, agenthost.ErrHostBinaryNotFound) {
			earlyMu.Lock()
			earlyEvents = nil
			earlyMu.Unlock()
			useAgentHost = false
			adp, err = s.resolveAdapter(wantProvider)
			if err == nil {
				live, err = adp.Open(ctx, openCfg)
			}
		} else {
			live, remote, err = rs, rs, oerr
		}
	}
	if !useAgentHost && live == nil && err == nil {
		live, err = adp.Open(ctx, openCfg)
		if err != nil && savedPID != "" && errors.Is(err, adapters.ErrSessionRestoreFailed) &&
			ctx.Err() == nil && !s.isDispatchStale(sessID, gen) {
			earlyMu.Lock()
			earlyEvents = nil
			earlyMu.Unlock()
			openCfg.SessionID = ""
			live, err = adp.Open(ctx, openCfg)
			if err == nil {
				sessionReplaced = true
			}
		}
	}
	if err != nil {
		if len(mcpServers) > 0 && s.opts.OnSessionClosed != nil {
			s.opts.OnSessionClosed(sessID)
		}
		return nil, nil, false, err
	}

	staleHost := remote != nil && s.opts.AgentHost != nil &&
		s.opts.AgentHost.IsHostHashStale(remote.HostRef().BinaryHash)
	s.liveMu.Lock()
	if ctx.Err() != nil || s.dispatchGen[sessID] != gen || s.isSessionClosedLocked(sessID) {
		s.liveMu.Unlock()
		_ = live.Close(context.Background())
		if len(mcpServers) > 0 && s.opts.OnSessionClosed != nil {
			s.opts.OnSessionClosed(sessID)
		}
		return nil, nil, false, context.Canceled
	}
	entry.session = live
	entry.remote = remote
	entry.staleAgentHost = staleHost
	entry.freshSession = savedPID == "" || sessionReplaced
	s.liveSessions[sessID] = entry
	s.liveMu.Unlock()

	for {
		earlyMu.Lock()
		if len(earlyEvents) == 0 {
			earlyPhase = false
			earlyMu.Unlock()
			break
		}
		batch := earlyEvents
		earlyEvents = nil
		earlyMu.Unlock()
		for _, ev := range batch {
			if ev.Kind == adapters.EventHistoryReplay {
				s.applyLiveHistoryReplay(ctx, sessID, in.Epoch, ev.SessionID, in.MessageID, ev.ReplayMessages, ev.Usage)
				continue
			}
			s.handleLiveAdapterEvent(sessID, in.Epoch, entry, ev)
		}
	}

	if lister, ok := liveCapability[adapters.CommandLister](
		live, func(c agenthost.SessionCapabilities) bool { return c.CommandLister },
	); ok {
		if cmds, cerr := lister.ListCommands(ctx); cerr == nil && len(cmds) > 0 {
			s.handleLiveCommandsEvent(ctx, sessID, s.getLiveTurn(sessID, in.Epoch), cmds)
		}
	}
	if ml, ok := liveCapability[adapters.ModelLister](
		live, func(c agenthost.SessionCapabilities) bool { return c.ModelLister },
	); ok && s.catalog != nil {
		if liveModels, merr := ml.ListModels(ctx); merr == nil && len(liveModels) > 0 {
			scopeKind := strings.TrimSpace(in.Session.ProviderKind)
			if scopeKind == "" {
				scopeKind = wantProvider
			}
			_, _ = s.catalog.MergeLiveModels(ctx, catalog.Scope{
				ScopeKey:   scopeKind,
				AccountKey: accountHome,
				AgentKind:  scopeKind,
				WSLDistro:  wslDistro,
			}, liveModels)
		}
	}

	pid := strings.TrimSpace(live.SessionID())
	if sessionReplaced || (pid != "" && pid != in.Session.ProviderSessionID) {
		s.updateProviderSessionID(ctx, sessID, pid)
	}
	return live, entry, sessionReplaced, nil
}

// ReopenSessionRuntime clears the in-memory closed-session barriers when a
// previously closed chat session ID is explicitly recreated by another service.
func (s *Service) ReopenSessionRuntime(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	s.liveMu.Lock()
	delete(s.closedSessions, sid)
	s.liveMu.Unlock()
	if s.prompts != nil {
		s.prompts.ReopenSession(sid)
	}
}

// ResetLiveSession closes any idle cached live adapter process for sessionID,
// or marks an active one stale so the next turn launches with fresh overrides.
func (s *Service) ResetLiveSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	s.liveMu.Lock()
	s.liveResetGen[sid]++
	entry := s.liveSessions[sid]
	s.liveMu.Unlock()
	if toClose := s.detachIdleLiveSession(sid, entry); toClose != nil {
		_ = toClose.Close(context.Background())
	}
}

func (s *Service) detachIdleLiveSession(sid string, entry *liveSessionEntry) adapters.LiveSession {
	if entry == nil || entry.session == nil {
		return nil
	}
	s.liveMu.Lock()
	turn := s.liveTurns[sid]
	s.liveMu.Unlock()
	if turn != nil {
		turn.mu.Lock()
		defer turn.mu.Unlock()
	}
	var toClose adapters.LiveSession
	s.liveMu.Lock()
	cur := s.liveSessions[sid]
	turnUnchanged := s.liveTurns[sid] == turn
	gen := s.dispatchGen[sid]
	dispatchActive := false
	for _, hGen := range s.activeDispatches[sid] {
		if hGen == gen {
			dispatchActive = true
			break
		}
	}
	turnBusy := turn != nil && ((turn.active && !turn.finished) || turn.compacting)
	if cur == entry && cur.session != nil && turnUnchanged && !turnBusy && !dispatchActive {
		delete(s.liveSessions, sid)
		toClose = cur.session
	}
	s.liveMu.Unlock()
	return toClose
}

func (s *Service) currentLiveSession(sessionID string) (adapters.LiveSession, *liveSessionEntry) {
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	var live adapters.LiveSession
	if entry != nil {
		live = entry.session
	}
	s.liveMu.Unlock()
	return live, entry
}

func (s *Service) updateProviderSessionID(ctx context.Context, sessionID, pid string) {
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_sessions SET provider_session_id = ?, updated_at = ?
		 WHERE id = ? AND closed_at IS NULL AND claim_status != 'closed'`,
		pid, chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
	if strings.TrimSpace(pid) != "" && s.opts.OnProviderSessionBound != nil {
		go s.opts.OnProviderSessionBound(sessionID, strings.TrimSpace(pid))
	}
}

func (s *Service) currentLivePermissionMode(
	reqCtx context.Context,
	sessionID, providerKind string,
) adapters.PermissionMode {
	qctx := reqCtx
	if qctx == nil {
		qctx = context.Background()
	}
	if _, hasDeadline := qctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		qctx, cancel = context.WithTimeout(qctx, 2*time.Second)
		defer cancel()
	}
	st, err := s.journal.GetState(qctx, sessionID)
	if err != nil {
		return adapters.PermissionAsk
	}
	return mapDeliveryPermToAdapter(providerKind, delivery.PermissionMode(strings.TrimSpace(st.PermissionMode)))
}

func mapDeliveryPermToAdapter(provider string, mode delivery.PermissionMode) adapters.PermissionMode {
	if strings.EqualFold(strings.TrimSpace(provider), "pi") {
		return adapters.PermissionFullAccess
	}
	switch mode {
	case delivery.PermissionAcceptEdits:
		return adapters.PermissionAcceptEdits
	case delivery.PermissionAuto:
		return adapters.PermissionAuto
	case delivery.PermissionFullAccess:
		return adapters.PermissionFullAccess
	case delivery.PermissionOwn:
		return adapters.PermissionOwn
	default:
		return adapters.PermissionAsk
	}
}

func (s *Service) evictLiveSessionEntry(sessionID string, target *liveSessionEntry, markLost bool) bool {
	if target != nil && markLost {
		target.lost.Store(true)
	}
	var toClose adapters.LiveSession
	evicted := false
	s.liveMu.Lock()
	if cur, ok := s.liveSessions[sessionID]; ok && cur != nil && (target == nil || cur == target) {
		delete(s.liveSessions, sessionID)
		toClose = cur.session
		evicted = true
	}
	s.liveMu.Unlock()
	if toClose != nil {
		_ = toClose.Close(context.Background())
	}
	return evicted
}

func (s *Service) handleLiveAdapterEvent(
	sessionID, fallbackEpoch string,
	entry *liveSessionEntry,
	ev adapters.SessionEvent,
) {
	if ev.Kind == adapters.EventSessionLost {
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent process exited unexpectedly"
		}
		ctx := s.getSessionLiveCtx(sessionID, entry)
		if !s.evictLiveSessionEntry(sessionID, entry, true) {
			return
		}
		if ctx == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
			return
		}
		turn := s.currentLiveTurn(sessionID)
		if turn == nil {
			return
		}
		turn.mu.Lock()
		belongs := turn.entry == nil || turn.entry == entry
		active := turn.active && !turn.finished
		turn.mu.Unlock()
		if belongs && active {
			s.recordLiveTurnFailure(ctx, sessionID, turn, detail)
		}
		return
	}
	ctx, turn, ok := s.acquireLiveEventTarget(sessionID, fallbackEpoch, entry)
	if !ok {
		return
	}
	switch ev.Kind {
	case adapters.EventTurnStarted:
		if strings.TrimSpace(ev.ProducerAgentID) != "" {
			s.handleLiveSubagentStatus(ctx, sessionID, turn, ev, "running", "running")
			return
		}
		s.handleLiveTurnStarted(ctx, sessionID, turn, ev.TurnID)

	case adapters.EventTextDelta:
		if strings.TrimSpace(ev.ProducerAgentID) == "" && ev.Delta != "" {
			turn.mu.Lock()
			turn.speed.ObserveDelta(time.Now(), "text", ev.Delta)
			turn.stepSpeedCalibrated = false
			turn.mu.Unlock()
		}
		s.handleLiveTextDelta(ctx, sessionID, turn, ev.ItemID, ev.Delta, false, ev.ProducerAgentID, ev.ProducerParentRef)

	case adapters.EventThinkingDelta:
		if strings.TrimSpace(ev.ProducerAgentID) == "" && ev.Delta != "" {
			turn.mu.Lock()
			turn.speed.ObserveDelta(time.Now(), "thinking", ev.Delta)
			turn.stepSpeedCalibrated = false
			turn.mu.Unlock()
		}
		s.handleLiveTextDelta(ctx, sessionID, turn, ev.ItemID, ev.Delta, true, ev.ProducerAgentID, ev.ProducerParentRef)

	case adapters.EventToolStart, adapters.EventToolUpdate, adapters.EventToolEnd:
		if ev.Kind == adapters.EventToolStart && strings.TrimSpace(ev.ProducerAgentID) == "" {
			turn.mu.Lock()
			turn.speed.MarkStepBoundary()
			turn.mu.Unlock()
			if turn.entry != nil {
				s.liveMu.Lock()
				if turn.entry.freshSession && !turn.entry.firstReqBaselineDone {
					turn.entry.firstReqToolStarts++
				}
				s.liveMu.Unlock()
			}
		}
		s.handleLiveToolEvent(ctx, sessionID, turn, ev)

	case adapters.EventUsage:
		s.handleLiveUsageEvent(ctx, sessionID, turn, ev.Usage)

	case adapters.EventPlan:
		s.handleLivePlanEvent(ctx, sessionID, turn, ev.Plan)

	case adapters.EventCompactionStart:
		s.handleLiveCompactionStartEvent(ctx, sessionID, turn)

	case adapters.EventCompaction:
		s.handleLiveCompactionEvent(ctx, sessionID, turn, ev)

	case adapters.EventNotice:
		s.handleLiveNoticeEvent(ctx, sessionID, turn, ev.Detail, ev.NoticeLevel, ev.Transient)

	case adapters.EventCommands:
		s.handleLiveCommandsEvent(ctx, sessionID, turn, ev.Commands)

	case adapters.EventTitle:
		s.handleLiveTitleEvent(ctx, sessionID, turn, ev.Detail)

	case adapters.EventHistoryReplay:
		beforeID := ""
		if turn != nil {
			turn.mu.Lock()
			if !turn.turnStartedEmitted {
				beforeID = turn.userMessageID
			}
			turn.mu.Unlock()
		}
		s.applyLiveHistoryReplay(ctx, sessionID, fallbackEpoch, ev.SessionID, beforeID, ev.ReplayMessages, ev.Usage)

	case adapters.EventTurnCompleted:
		if strings.TrimSpace(ev.ProducerAgentID) != "" {
			s.handleLiveSubagentCompleted(ctx, sessionID, turn, ev)
			return
		}
		reason := strings.ToLower(strings.TrimSpace(ev.StopReason))
		if reason == "cancelled" || reason == "canceled" || reason == "interrupted" {
			s.finalizeLiveTurn(ctx, sessionID, turn, "cancelled", "")
			s.maybeReleaseSessionOwnership(ctx, sessionID)
			s.maybeRolloverStaleHostedSession(sessionID)
		} else {
			s.completeLiveTurn(ctx, sessionID, turn)
		}

	case adapters.EventError:
		detail := strings.TrimSpace(ev.Detail)
		if detail == "" {
			detail = "agent reported an error"
		}
		s.recordLiveTurnFailure(ctx, sessionID, turn, detail)
	}
}

func (s *Service) handleLiveSubagentCompleted(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	ev adapters.SessionEvent,
) {
	reason := strings.ToLower(strings.TrimSpace(ev.StopReason))
	subStatus := "done"
	lifecycle := "completed"
	switch reason {
	case "failed", "error", "errored":
		subStatus = "failed"
		lifecycle = "failed"
	case "cancelled", "canceled", "interrupted", "stopped", "killed":
		subStatus = "stopped"
		lifecycle = "cancelled"
	}
	s.handleLiveSubagentStatus(ctx, sessionID, turn, ev, subStatus, lifecycle)
}

func mergeLiveSubagentMeta(
	store *map[string]liveSubagentMeta,
	prodID, aliasID, name string,
) (string, string) {
	if *store == nil {
		*store = make(map[string]liveSubagentMeta)
	}
	meta := (*store)[prodID]
	if aliasID != "" {
		meta.aliasID = aliasID
	} else {
		aliasID = meta.aliasID
	}
	if name != "" {
		meta.name = name
	} else {
		name = meta.name
	}
	(*store)[prodID] = meta
	return aliasID, name
}

func (s *Service) handleLiveSubagentStatus(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	ev adapters.SessionEvent,
	subStatus string,
	lifecycle string,
) {
	prodID := strings.TrimSpace(ev.ProducerAgentID)
	if prodID == "" || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	aliasID := strings.TrimSpace(ev.ItemID)
	if aliasID == prodID {
		aliasID = ""
	}
	name := strings.TrimSpace(ev.Detail)
	turn.mu.Lock()
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	tid := turn.turnID
	entry := turn.entry
	if entry == nil {
		aliasID, name = mergeLiveSubagentMeta(&turn.subagentMeta, prodID, aliasID, name)
	}
	turn.mu.Unlock()
	if entry != nil {
		entry.subagentMetaMu.Lock()
		aliasID, name = mergeLiveSubagentMeta(&entry.subagentMeta, prodID, aliasID, name)
		entry.subagentMetaMu.Unlock()
	}
	payload := map[string]any{
		"subagent_status": subStatus,
	}
	if reason := strings.TrimSpace(ev.StopReason); reason != "" {
		payload["stop_reason"] = strings.ToLower(reason)
	}
	if aliasID != "" {
		payload["alias_id"] = aliasID
	}
	if name != "" {
		payload["name"] = name
	}
	payloadRaw, _ := json.Marshal(payload)
	payloadJSON := string(payloadRaw)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	itemID := "sub-status:" + prodID
	if !s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: tid,
		kind: chatjournal.ItemKindStatus, role: "system",
		producerAgentID: prodID, producerParentRef: strings.TrimSpace(ev.ProducerParentRef),
		lifecycle: lifecycle, payloadJSON: payloadJSON,
		checkClearGen: true, expectedClearGen: turnClearGen,
	}) {
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		TurnRunning: running,
		Items: []chatjournal.WireItem{{
			ItemID:            itemID,
			TurnItemID:        tid,
			Kind:              chatjournal.ItemKindStatus,
			Role:              "system",
			ProducerAgentID:   prodID,
			ProducerParentRef: strings.TrimSpace(ev.ProducerParentRef),
			LifecycleState:    lifecycle,
			PayloadJSON:       payloadJSON,
		}},
	})
}

func (s *Service) handleLiveTurnStarted(ctx context.Context, sessionID string, turn *liveTurnState, rawTurnID string) {
	now := time.Now().UTC()
	s.liveMu.Lock()
	curGen := s.dispatchGen[sessionID]
	curClearGen := s.clearGen[sessionID]
	s.liveMu.Unlock()

	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()
	turn.mu.Lock()
	turnClearGen := turn.clearGen
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || turn.stopped ||
		turn.dispatchGen != curGen || turnClearGen != curClearGen {
		turn.mu.Unlock()
		return
	}
	newTID := strings.TrimSpace(rawTurnID)
	oldTID := turn.turnID
	wasFinished := turn.finished
	wasStartedEmitted := turn.turnStartedEmitted
	turnChanged := newTID != "" && oldTID != "" && newTID != oldTID
	resetForNewTurn := wasFinished || (turnChanged && wasStartedEmitted)
	var staleIDs []string
	var activeItemIDs []string
	if resetForNewTurn {
		for _, ent := range turn.order {
			staleIDs = append(staleIDs, ent.itemID)
		}
		turn.userMessageID = ""
		if newTID == "" {
			turn.turnID = ""
		}
		turn.finished = false
		turn.compacting = false
		turn.compactingStartedAt = time.Time{}
		s.liveMu.Lock()
		turn.completed = false
		s.liveMu.Unlock()
		turn.order = nil
		clear(turn.activeText)
		clear(turn.tools)
		turn.speed.Reset()
		turn.stepSpeedCalibrated = false
		turn.startedAt = now
		turn.turnStartedEmitted = false
	} else if turnChanged {
		for _, ent := range turn.order {
			activeItemIDs = append(activeItemIDs, ent.itemID)
		}
	}
	if newTID != "" {
		turn.turnID = newTID
	}
	if turn.turnID == "" {
		turn.turnID = newChatID("turn")
	}
	if turn.startedAt.IsZero() {
		turn.startedAt = now
	}
	turn.active = true
	shouldEmit := !turn.turnStartedEmitted || turnChanged
	turn.turnStartedEmitted = true
	tid := turn.turnID
	epoch := turn.epoch
	userMsgID := turn.userMessageID
	startedAt := turn.startedAt
	turn.mu.Unlock()

	if len(staleIDs) > 0 {
		s.FlushStream(sessionID)
		s.forgetStreamItems(sessionID, staleIDs...)
	}
	var removedTurnIDs []string
	if !resetForNewTurn && turnChanged {
		s.updateStreamTurnID(sessionID, tid, activeItemIDs...)
		if s.rebindTurnItemID(ctx, sessionID, epoch, oldTID, tid, userMsgID, wasStartedEmitted) {
			removedTurnIDs = []string{oldTID}
		}
	}
	if userMsgID != "" {
		s.setSubmissionDispatchState(ctx, sessionID, epoch, userMsgID, "accepted")
	}
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET active_turn_item_id = ?, last_activity_at = ?
		 WHERE session_id = ?
		   AND EXISTS (
			SELECT 1 FROM chat_sessions s
			WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
		   )`,
		tid, chatjournal.FormatTime(now), sessionID,
	)
	s.claimSessionOwnership(ctx, sessionID, "")
	if shouldEmit && ctx.Err() == nil && !s.isSessionClosed(sessionID) && s.sessionClearGen(sessionID) == turnClearGen {
		turnPayload := encodeTurnPayload(tid, userMsgID, startedAt, time.Time{}, "running", 0, 0, 0, 0, nil)
		if s.persistItem(ctx, persistItemReq{
			sessionID: sessionID, epoch: epoch, itemID: tid, turnID: tid,
			kind: chatjournal.ItemKindTurn, lifecycle: "running", payloadJSON: turnPayload,
			checkClearGen: true, expectedClearGen: turnClearGen,
		}) && ctx.Err() == nil && !s.isSessionClosed(sessionID) {
			s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
				Type:           chatjournal.WireEventBatch,
				Epoch:          epoch,
				RemovedItemIDs: removedTurnIDs,
				Items: []chatjournal.WireItem{{
					ItemID:         tid,
					Kind:           chatjournal.ItemKindTurn,
					TurnItemID:     tid,
					LifecycleState: "running",
					PayloadJSON:    turnPayload,
					CreatedAt:      chatjournal.FormatTime(startedAt),
				}},
				TurnRunning: true,
			})
		}
	}
}

func (s *Service) rebindTurnItemID(
	ctx context.Context,
	sessionID, epoch, oldTID, newTID, userMsgID string,
	deletePlaceholderTurn bool,
) bool {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || newTID == "" || oldTID == newTID {
		return false
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return false
	}
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	_, _ = s.db.ExecContext(
		ctx,
		`UPDATE chat_items
		 SET turn_item_id = ?, updated_at = ?
		 WHERE session_id = ? AND epoch = ? AND kind != ?
		   AND (turn_item_id = ? OR (? <> '' AND item_id = ?))`,
		newTID, nowRaw, sessionID, epoch, string(chatjournal.ItemKindTurn), oldTID, userMsgID, userMsgID,
	)
	if deletePlaceholderTurn && oldTID != "" {
		res, err := s.db.ExecContext(
			ctx,
			`DELETE FROM chat_items
			 WHERE session_id = ? AND epoch = ? AND item_id = ? AND kind = ?`,
			sessionID, epoch, oldTID, string(chatjournal.ItemKindTurn),
		)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				return true
			}
		}
	}
	return false
}

func (s *Service) sealProducerTextSegmentUnderToolEmitMu(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	producerAgentID string,
) {
	prodID := strings.TrimSpace(producerAgentID)
	turn.mu.Lock()
	if prodID == "" && turn.finished {
		turn.mu.Unlock()
		return
	}
	seg := turn.activeText[prodID]
	if seg == nil {
		turn.mu.Unlock()
		return
	}
	delete(turn.activeText, prodID)
	now := time.Now().UTC()
	seg.lifecycle = "completed"
	seg.completedAt = now
	segID := seg.itemID
	segRole := seg.role
	segProd := seg.producerAgentID
	segParent := seg.producerParentRef
	segText := seg.buf.String()
	segStart := seg.startedAt
	tid := turn.turnID
	epoch := turn.epoch
	turnRunning := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	turn.mu.Unlock()

	s.flushAndSealTextSegment(
		ctx, sessionID, epoch, tid, segID, segRole, segProd, segParent,
		segText, segStart, now, "completed", turnRunning, turnClearGen,
	)
	turn.mu.Lock()
	seg.persisted = true
	seg.buf.Reset()
	turn.mu.Unlock()
}

func (s *Service) flushAndSealTextSegment(
	ctx context.Context,
	sessionID, epoch, turnID, itemID, role, producerAgentID, producerParentRef, text string,
	startedAt, completedAt time.Time,
	lifecycle string,
	turnRunning bool,
	expectedClearGen uint64,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != expectedClearGen {
		s.forgetStreamItems(sessionID, itemID)
		return
	}
	if strings.TrimSpace(text) == "" {
		s.forgetStreamItems(sessionID, itemID)
		s.FlushStream(sessionID)
		return
	}
	s.FlushStream(sessionID)
	s.forgetStreamItems(sessionID, itemID)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != expectedClearGen {
		return
	}
	durMs := durationMillis(startedAt, completedAt)
	payloadJSON := encodeSegmentPayload(text, startedAt, completedAt, durMs)
	if !s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: turnID,
		kind: chatjournal.ItemKindMessage, role: role,
		producerAgentID: producerAgentID, producerParentRef: producerParentRef,
		lifecycle: lifecycle, payloadJSON: payloadJSON,
		checkClearGen: true, expectedClearGen: expectedClearGen,
	}) {
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != expectedClearGen {
		return
	}
	s.emitWireBatchAtClearGen(sessionID, epoch, expectedClearGen, []chatjournal.WireItem{{
		ItemID:            itemID,
		Kind:              chatjournal.ItemKindMessage,
		Role:              role,
		ProducerAgentID:   producerAgentID,
		ProducerParentRef: producerParentRef,
		TurnItemID:        turnID,
		LifecycleState:    lifecycle,
		Text:              text,
		DurationMs:        durMs,
		PayloadJSON:       payloadJSON,
		CreatedAt:         chatjournal.FormatTime(startedAt),
		UpdatedAt:         chatjournal.FormatTime(completedAt),
	}}, turnRunning)
}

func (s *Service) handleLiveTextDelta(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	evItemID, delta string,
	reasoning bool,
	producerAgentID, producerParentRef string,
) {
	if delta == "" {
		return
	}
	role := "assistant"
	entryKind := liveItemAssistant
	prefix := "asst"
	if reasoning {
		role = "reasoning"
		entryKind = liveItemReasoning
		prefix = "think"
	}
	provID := strings.TrimSpace(evItemID)
	prodID := strings.TrimSpace(producerAgentID)
	parentRef := strings.TrimSpace(producerParentRef)

	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()

	turn.mu.Lock()
	if (prodID == "" && turn.finished) || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		turn.mu.Unlock()
		return
	}
	curSeg := turn.activeText[prodID]
	needSeal := curSeg != nil && (curSeg.role != role ||
		(provID != "" && curSeg.providerItemID != "" && curSeg.providerItemID != provID))
	turn.mu.Unlock()

	if needSeal {
		s.sealProducerTextSegmentUnderToolEmitMu(ctx, sessionID, turn, prodID)
	}

	now := time.Now().UTC()
	turn.mu.Lock()
	if (prodID == "" && turn.finished) || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		turn.mu.Unlock()
		return
	}
	if prodID == "" {
		turn.active = true
		if turn.startedAt.IsZero() {
			turn.startedAt = now
		}
	}
	seg := turn.activeText[prodID]
	if seg == nil {
		itemID := newChatID(prefix)
		if prodID != "" && provID != "" {
			itemID = provID
		}
		seg = &liveTextSegment{
			itemID:            itemID,
			providerItemID:    provID,
			producerAgentID:   prodID,
			producerParentRef: parentRef,
			role:              role,
			startedAt:         now,
			lifecycle:         "running",
		}
		if turn.activeText == nil {
			turn.activeText = make(map[string]*liveTextSegment)
		}
		turn.activeText[prodID] = seg
		turn.order = append(turn.order, liveTurnOrderEntry{
			kind:    entryKind,
			itemID:  seg.itemID,
			segment: seg,
		})
	} else {
		if seg.providerItemID == "" && provID != "" {
			seg.providerItemID = provID
		}
		if seg.producerParentRef == "" && parentRef != "" {
			seg.producerParentRef = parentRef
		}
	}
	appendCappedStreamText(&seg.buf, delta)
	itemID := seg.itemID
	tid := turn.turnID
	epoch := turn.epoch
	turnFinished := turn.finished
	turnClearGen := turn.clearGen
	var segText string
	var segStart time.Time
	if prodID != "" && turnFinished {
		segText = seg.buf.String()
		segStart = seg.startedAt
	}
	turn.mu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	if prodID != "" {
		s.setStreamToolMeta(sessionID, epoch, itemID, streamItemMeta{
			kind:              chatjournal.ItemKindMessage,
			role:              role,
			producerAgentID:   prodID,
			producerParentRef: parentRef,
			turnItemID:        tid,
			createdAt:         chatjournal.FormatTime(now),
		})
	}
	_ = s.publishStreamText(ctx, sessionID, epoch, itemID, chatjournal.ItemKindMessage, role, tid, delta, true, false)
	if prodID != "" && turnFinished {
		s.flushAndSealTextSegment(
			ctx, sessionID, epoch, tid, itemID, role, prodID, parentRef,
			segText, segStart, now, "completed", false, turnClearGen,
		)
		turn.mu.Lock()
		seg.persisted = true
		seg.buf.Reset()
		turn.mu.Unlock()
	}
}

func appendCappedStreamText(b *strings.Builder, delta string) {
	if delta == "" {
		return
	}
	rem := chatjournal.MaxStreamedTextBytes - b.Len()
	if rem <= 0 {
		return
	}
	if len(delta) <= rem {
		b.WriteString(delta)
		return
	}
	if rem >= len(chatjournal.StreamTruncationMarker) {
		b.WriteString(chatjournal.TruncateUTF8(delta, rem-len(chatjournal.StreamTruncationMarker)))
		b.WriteString(chatjournal.StreamTruncationMarker)
		return
	}
	b.WriteString(chatjournal.TruncateUTF8(delta, rem))
}

func (s *Service) turnWireSnapshot(sessionID string, turn *liveTurnState) (epoch, turnID string, running bool, clearGen uint64) {
	if turn != nil {
		turn.mu.Lock()
		epoch = turn.epoch
		turnID = turn.turnID
		running = turn.active && !turn.finished
		clearGen = turn.clearGen
		turn.mu.Unlock()
	} else {
		clearGen = s.sessionClearGen(sessionID)
	}
	if !running {
		running = s.hasActiveDispatch(sessionID)
	}
	return epoch, turnID, running, clearGen
}

func (s *Service) handleLiveUsageEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
) {
	if usage == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	usageJSON, changed := s.applyAndPersistLiveUsageStatus(ctx, sessionID, turn, usage)
	if usageJSON == "" || !changed {
		return
	}
	epoch, _, running, turnClearGen := s.turnWireSnapshot(sessionID, turn)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:             chatjournal.WireEventBatch,
		Epoch:            epoch,
		TurnRunning:      running,
		ContextUsageJSON: usageJSON,
	})
}

func estimateSpeedForUsage(
	speed *adapters.StreamSpeedTracker,
	outputTokens int64,
	live, turnCumulative bool,
) (float64, string) {
	if turnCumulative {
		return speed.EstimateTurn(outputTokens, live)
	}
	return speed.Estimate(outputTokens, live)
}

func shouldCarryPersistedTotal(resetCtx, authCtx, preserveCtx bool, merged, prev adapters.TokenUsage) bool {
	if resetCtx || authCtx || prev.TotalTokens <= 0 {
		return false
	}
	if preserveCtx {
		return true
	}
	return merged.TotalTokens <= 0 &&
		merged.InputTokens == 0 && merged.OutputTokens == 0 &&
		merged.CacheReadTokens == 0 && merged.CacheWriteTokens == 0
}

func (s *Service) applyAndPersistLiveUsage(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
) string {
	usageJSON, _ := s.applyAndPersistLiveUsageStatus(ctx, sessionID, turn, usage)
	return usageJSON
}

func (s *Service) applyAndPersistLiveUsageStatus(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
) (string, bool) {
	return s.applyAndPersistLiveUsageWithOpts(ctx, sessionID, turn, usage, false)
}

func (s *Service) applyAndPersistLiveUsageWithOpts(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
	compactionFloor bool,
) (string, bool) {
	if usage == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return "", false
	}
	merged := *usage
	resetCtx := merged.ResetContext
	authCtx := merged.AuthoritativeContext
	preserveCtx := merged.PreserveContext
	turnCum := merged.TurnCumulative

	var entry *liveSessionEntry
	if turn != nil {
		entry = turn.entry
	}
	sharedEntry := entry != nil
	if !sharedEntry {
		entry = &liveSessionEntry{}
	}

	needSeed := !sharedEntry
	providerKind := ""
	if sharedEntry {
		s.liveMu.Lock()
		needSeed = !entry.usageSeeded
		providerKind = entry.providerKind
		s.liveMu.Unlock()
	}
	var prevPersisted adapters.TokenUsage
	var prevRaw string
	var hasPrevPersisted bool
	if rdb := s.readDB(); (needSeed || providerKind == "") && rdb != nil {
		var queriedProvider string
		if rdb.QueryRowContext(
			ctx,
			`SELECT st.context_usage_json, s.provider_kind
			 FROM chat_state st JOIN chat_sessions s ON s.id = st.session_id
			 WHERE st.session_id = ?`,
			sessionID,
		).Scan(&prevRaw, &queriedProvider) == nil {
			if providerKind == "" {
				providerKind = strings.TrimSpace(queriedProvider)
			}
			if needSeed && strings.TrimSpace(prevRaw) != "" {
				if json.Unmarshal([]byte(prevRaw), &prevPersisted) == nil {
					hasPrevPersisted = true
				}
			}
		}
	}
	if merged.ContextWindow > 0 {
		merged.ContextWindow = adapters.EffectiveProviderContextWindow(providerKind, merged.ContextWindow)
	}

	var turnID string
	var liveRunning bool
	var estTPS float64
	var estKind string
	var stepCalibrated bool
	if turn != nil {
		turn.mu.Lock()
		turnID = turn.turnID
		liveRunning = turn.active && !turn.finished
		stepCalibrated = turn.stepSpeedCalibrated
		if !resetCtx {
			estTPS, estKind = estimateSpeedForUsage(&turn.speed, merged.OutputTokens, liveRunning && merged.OutputTokens <= 0, turnCum)
			if !turnCum && merged.OutputTokens > 0 &&
				(isFinitePositive(merged.OutputTokensPerSec) || estKind == "calibrated") {
				turn.stepSpeedCalibrated = true
				turn.speed.MarkStepBoundary()
			}
		}
		turn.mu.Unlock()
	}

	if sharedEntry {
		s.liveMu.Lock()
	}
	if !entry.usageSeeded {
		entry.usageSeeded = true
		if hasPrevPersisted {
			entry.usageLedger.seedFromPersisted(prevPersisted)
			if entry.contextWindow <= 0 && prevPersisted.ContextWindow > 0 {
				entry.contextWindow = prevPersisted.ContextWindow
			}
			if entry.instructionsTokens <= 0 && prevPersisted.InstructionsTokens > 0 {
				entry.instructionsTokens = prevPersisted.InstructionsTokens
			}
			if entry.lastTotalTokens <= 0 && prevPersisted.TotalTokens > 0 {
				entry.lastTotalTokens = prevPersisted.TotalTokens
			}
			if entry.lastOutputTPS <= 0 && prevPersisted.OutputTokensPerSec > 0 {
				entry.lastOutputTPS = prevPersisted.OutputTokensPerSec
				entry.lastSpeedKind = prevPersisted.OutputSpeedKind
			}
			entry.lastUsageJSON = prevRaw
			entry.lastPersistedUsage = prevPersisted
			entry.lastPersistedUsageJSON = prevRaw
			entry.lastPersistedUsageAt = time.Now()
		}
	}
	if merged.ContextWindow > 0 {
		entry.contextWindow = merged.ContextWindow
	} else if entry.contextWindow > 0 {
		entry.contextWindow = adapters.EffectiveProviderContextWindow(providerKind, entry.contextWindow)
		merged.ContextWindow = entry.contextWindow
	}
	prevTotalSnap := adapters.TokenUsage{TotalTokens: entry.lastTotalTokens}
	if shouldCarryPersistedTotal(resetCtx, authCtx, preserveCtx, merged, prevTotalSnap) {
		merged.TotalTokens = entry.lastTotalTokens
	}
	cachedInstr := entry.instructionsTokens
	entry.usageLedger.apply(turnID, &merged)
	keepCalibrated := stepCalibrated && entry.lastSpeedKind == "calibrated" && isFinitePositive(entry.lastOutputTPS)
	if isFinitePositive(merged.OutputTokensPerSec) && !(merged.OutputSpeedKind == "live" && keepCalibrated) {
		entry.lastOutputTPS = merged.OutputTokensPerSec
		entry.lastSpeedKind = merged.OutputSpeedKind
	} else if isFinitePositive(estTPS) && !(estKind == "live" && keepCalibrated) {
		merged.OutputTokensPerSec = estTPS
		merged.OutputSpeedKind = estKind
		entry.lastOutputTPS = estTPS
		entry.lastSpeedKind = estKind
	} else if isFinitePositive(entry.lastOutputTPS) {
		merged.OutputTokensPerSec = entry.lastOutputTPS
		merged.OutputSpeedKind = entry.lastSpeedKind
	}
	if sharedEntry {
		s.liveMu.Unlock()
	}

	resolveResetInstr := func() int64 {
		effectiveInstr := merged.InstructionsTokens
		if effectiveInstr > 0 && sharedEntry {
			s.liveMu.Lock()
			entry.instructionsTokens = effectiveInstr
			s.liveMu.Unlock()
		}
		if effectiveInstr <= 0 {
			effectiveInstr = cachedInstr
		}
		return max(effectiveInstr, 0)
	}
	if resetCtx {
		merged.ContextReset = true
		merged.InputTokens = 0
		merged.OutputTokens = 0
		merged.CacheReadTokens = 0
		merged.CacheWriteTokens = 0
		effectiveInstr := resolveResetInstr()
		if merged.TotalTokens > 0 {
			if effectiveInstr > 0 {
				merged.InstructionsTokens = min(effectiveInstr, merged.TotalTokens)
				merged.ConversationTokens = max(merged.TotalTokens-merged.InstructionsTokens, 0)
			} else {
				merged.InstructionsTokens = 0
				merged.ConversationTokens = merged.TotalTokens
			}
		} else if compactionFloor && effectiveInstr > 0 {
			merged.TotalTokens = effectiveInstr
			merged.InstructionsTokens = effectiveInstr
			merged.ConversationTokens = 0
		} else {
			merged.InstructionsTokens = effectiveInstr
			merged.ConversationTokens = 0
		}
	} else if authCtx && merged.TotalTokens <= 0 {
		merged.ContextReset = true
		merged.InstructionsTokens = resolveResetInstr()
		merged.ConversationTokens = 0
	} else if preserveCtx && merged.TotalTokens <= 0 {
		merged.InputTokens = 0
		merged.OutputTokens = 0
		merged.CacheReadTokens = 0
		merged.CacheWriteTokens = 0
		merged.InstructionsTokens = resolveResetInstr()
		merged.ConversationTokens = 0
	} else {
		resolvedInstr := s.populateUsageBreakdown(ctx, sessionID, turn, &merged, cachedInstr)
		if resolvedInstr > 0 && sharedEntry {
			s.liveMu.Lock()
			entry.instructionsTokens = resolvedInstr
			s.liveMu.Unlock()
		}
	}
	if sharedEntry {
		s.liveMu.Lock()
		entry.lastTotalTokens = merged.TotalTokens
		s.liveMu.Unlock()
	}
	return s.persistMergedUsageWithForce(ctx, sessionID, turn, merged, compactionFloor || resetCtx || authCtx)
}

func (s *Service) persistMergedUsage(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	merged adapters.TokenUsage,
) string {
	usageJSON, _ := s.persistMergedUsageWithForce(ctx, sessionID, turn, merged, true)
	return usageJSON
}

const (
	usageDBThrottleInterval     = 2 * time.Second
	usageDBTotalTokenDelta      = 1024
	usageDBSessionOutTokenDelta = 512
)

func absInt64(v int64) int64 {
	if v < 0 {
		return -v
	}
	return v
}

func usageCountersChanged(prev, cur adapters.TokenUsage) bool {
	return prev.TotalTokens != cur.TotalTokens ||
		prev.InputTokens != cur.InputTokens ||
		prev.OutputTokens != cur.OutputTokens ||
		prev.CacheReadTokens != cur.CacheReadTokens ||
		prev.CacheWriteTokens != cur.CacheWriteTokens ||
		prev.SessionInputTokens != cur.SessionInputTokens ||
		prev.SessionOutputTokens != cur.SessionOutputTokens ||
		prev.SessionCacheReadTokens != cur.SessionCacheReadTokens ||
		prev.SessionCacheWriteTokens != cur.SessionCacheWriteTokens ||
		prev.InstructionsTokens != cur.InstructionsTokens ||
		prev.ConversationTokens != cur.ConversationTokens ||
		prev.ContextWindow != cur.ContextWindow ||
		prev.ContextReset != cur.ContextReset
}

func shouldPersistUsageToDB(prev, cur adapters.TokenUsage, lastPersistedAt, now time.Time) bool {
	if lastPersistedAt.IsZero() {
		return true
	}
	if cur.ContextWindow != prev.ContextWindow ||
		cur.InstructionsTokens != prev.InstructionsTokens ||
		cur.ContextReset != prev.ContextReset {
		return true
	}
	if absInt64(cur.TotalTokens-prev.TotalTokens) >= usageDBTotalTokenDelta ||
		absInt64(cur.SessionOutputTokens-prev.SessionOutputTokens) >= usageDBSessionOutTokenDelta ||
		absInt64(cur.SessionInputTokens-prev.SessionInputTokens) >= usageDBTotalTokenDelta {
		return true
	}
	return now.Sub(lastPersistedAt) >= usageDBThrottleInterval && usageCountersChanged(prev, cur)
}

func (s *Service) persistMergedUsageWithForce(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	merged adapters.TokenUsage,
	forceDB bool,
) (string, bool) {
	merged.UsageKey = ""
	merged.ResetContext = false
	turnRunning := false
	if turn != nil {
		cp := merged
		turn.mu.Lock()
		turn.lastUsage = &cp
		turnRunning = turn.active && !turn.finished
		turn.mu.Unlock()
	}
	raw, err := json.Marshal(&merged)
	if err != nil {
		return "", false
	}
	usageJSON := string(raw)
	now := time.Now()
	writeDB := forceDB || turn == nil || !turnRunning
	var entry *liveSessionEntry
	if turn != nil && turn.entry != nil {
		entry = turn.entry
		s.liveMu.Lock()
		same := entry.lastUsageJSON == usageJSON
		if !same {
			entry.lastUsageJSON = usageJSON
		}
		if !same && !writeDB {
			writeDB = shouldPersistUsageToDB(entry.lastPersistedUsage, merged, entry.lastPersistedUsageAt, now)
		} else if same && forceDB && entry.lastPersistedUsageJSON != usageJSON {
			writeDB = true
		}
		s.liveMu.Unlock()
		if same && !writeDB {
			return usageJSON, false
		}
		if same && writeDB {
			if s.db != nil {
				_, _ = s.db.ExecContext(
					ctx,
					`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
					 WHERE session_id = ?
					   AND EXISTS (
						SELECT 1 FROM chat_sessions s
						WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
					   )`,
					usageJSON, chatjournal.FormatTime(now.UTC()), sessionID,
				)
				s.liveMu.Lock()
				entry.lastPersistedUsage = merged
				entry.lastPersistedUsageJSON = usageJSON
				entry.lastPersistedUsageAt = now
				s.liveMu.Unlock()
			}
			return usageJSON, false
		}
	}
	if writeDB && s.db != nil {
		_, _ = s.db.ExecContext(
			ctx,
			`UPDATE chat_state SET context_usage_json = ?, last_activity_at = ?
			 WHERE session_id = ?
			   AND EXISTS (
				SELECT 1 FROM chat_sessions s
				WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
			   )`,
			usageJSON, chatjournal.FormatTime(now.UTC()), sessionID,
		)
		if entry != nil {
			s.liveMu.Lock()
			entry.lastPersistedUsage = merged
			entry.lastPersistedUsageJSON = usageJSON
			entry.lastPersistedUsageAt = now
			s.liveMu.Unlock()
		}
	}
	return usageJSON, true
}

func (s *Service) recordFreshSessionFirstPrompt(
	entry *liveSessionEntry,
	req adapters.PromptRequest,
	steer bool,
) {
	if entry == nil || steer || adapters.IsCompactCommand(req.Text) {
		return
	}
	s.liveMu.Lock()
	if !entry.freshSession || entry.firstPromptRecorded {
		s.liveMu.Unlock()
		return
	}
	entry.firstPromptRecorded = true
	entry.firstPromptEstTokens = estimatePromptRequestTokens(req)
	s.liveMu.Unlock()
}

func estimatePromptRequestTokens(req adapters.PromptRequest) int64 {
	var total int64
	mediaCount := 0
	if req.Text != "" {
		total += adapters.EstimatePromptTokens(req.Text, 0)
	}
	for _, p := range req.Parts {
		if p.Type == "image" {
			mediaCount++
		} else if p.Text != "" {
			total += adapters.EstimatePromptTokens(p.Text, 0)
		}
	}
	if mediaCount > 0 {
		total += adapters.EstimatePromptTokens("", mediaCount)
	}
	return total
}

func (s *Service) populateUsageBreakdown(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	usage *adapters.TokenUsage,
	cachedInstr int64,
) int64 {
	total := usage.TotalTokens
	if total <= 0 {
		total = usage.InputTokens + usage.OutputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
	}
	if total <= 0 {
		rawInstr := usage.InstructionsTokens
		if rawInstr <= 0 {
			rawInstr = cachedInstr
		}
		if rawInstr > 0 {
			usage.InstructionsTokens = rawInstr
			usage.ConversationTokens = 0
			return rawInstr
		}
		return cachedInstr
	}
	instr := usage.InstructionsTokens
	if instr <= 0 {
		instr = cachedInstr
	}
	if instr <= 0 && !usage.PreserveContext && turn != nil && turn.entry != nil {
		promptUsed := usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
		if promptUsed <= 0 {
			promptUsed = max(total-usage.OutputTokens, 0)
		}
		if promptUsed > 0 {
			s.liveMu.Lock()
			entry := turn.entry
			if entry.freshSession && entry.firstPromptRecorded && !entry.firstReqBaselineDone {
				singleReq := !usage.TurnCumulative || entry.firstReqToolStarts == 0
				entry.firstReqBaselineDone = true
				if singleReq && entry.firstReqCompletedToolB <= 1024 && promptUsed > entry.firstPromptEstTokens {
					instr = promptUsed - entry.firstPromptEstTokens
				}
			}
			s.liveMu.Unlock()
		}
	}
	if instr <= 0 && !usage.PreserveContext {
		if turn1ConvEst, ok := s.estimateTurn1BaselineConvTokens(ctx, sessionID); ok {
			promptUsed := usage.InputTokens + usage.CacheReadTokens + usage.CacheWriteTokens
			if promptUsed <= 0 {
				promptUsed = max(total-usage.OutputTokens, 0)
			}
			if promptUsed > turn1ConvEst {
				instr = promptUsed - turn1ConvEst
			}
		}
	}
	rawInstr := instr
	if rawInstr > 0 {
		clampedInstr := min(rawInstr, total)
		usage.InstructionsTokens = clampedInstr
		usage.ConversationTokens = max(total-clampedInstr, 0)
		return rawInstr
	}
	usage.InstructionsTokens = 0
	usage.ConversationTokens = total
	return cachedInstr
}

func (s *Service) estimateTurn1BaselineConvTokens(ctx context.Context, sessionID string) (int64, bool) {
	rdb := s.readDB()
	if rdb == nil {
		return 0, false
	}
	s.liveMu.Lock()
	ineligible := s.turn1Ineligible[sessionID]
	s.liveMu.Unlock()
	if ineligible {
		return 0, false
	}
	var userCount, assistantCount, toolCount, specialStatusCount, attachCount int
	var userBytes, toolBytes int64
	err := rdb.QueryRowContext(ctx, `
		SELECT
			COALESCE(SUM(CASE WHEN i.kind = 'message' AND i.role = 'user' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'message' AND i.role = 'assistant' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'tool-call' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'status' AND (
				i.payload_json LIKE '%"harness-switched"%' OR i.payload_json LIKE '%"compaction"%'
			) THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'message' AND i.role = 'user'
				AND i.payload_json LIKE '%"attachments":[{%' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'message' AND i.role = 'user' THEN LENGTH(i.payload_json) ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN i.kind = 'tool-call' THEN LENGTH(i.payload_json) ELSE 0 END), 0)
		FROM chat_items i
		JOIN chat_state st ON st.session_id = i.session_id AND st.epoch = i.epoch
		WHERE i.session_id = ?
		  AND i.sequence > st.context_boundary
		  AND i.kind IN ('message', 'tool-call', 'status')`,
		sessionID,
	).Scan(&userCount, &assistantCount, &toolCount, &specialStatusCount, &attachCount, &userBytes, &toolBytes)
	if err != nil {
		return 0, false
	}
	permIneligible := userCount > 1 || assistantCount > 1 || specialStatusCount > 0 ||
		attachCount > 0 || toolCount > 1 || (toolCount == 1 && toolBytes > 1024)
	if permIneligible {
		s.liveMu.Lock()
		if s.turn1Ineligible == nil {
			s.turn1Ineligible = make(map[string]bool)
		}
		s.turn1Ineligible[sessionID] = true
		s.liveMu.Unlock()
		return 0, false
	}
	if userCount != 1 {
		return 0, false
	}
	totalBytes := userBytes + toolBytes
	if totalBytes <= 0 {
		return 0, true
	}
	return max(totalBytes/4, 1), true
}

func (s *Service) clearFinishedPlanOnNewTurn(
	ctx context.Context,
	sessionID, epoch string,
	clearGen uint64,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	steps := s.getCachedPlanSteps(sessionID)
	if len(steps) == 0 {
		if opts := s.loadSessionOptions(ctx, sessionID); strings.TrimSpace(opts.PlanStepsJSON) != "" {
			var parsed []adapters.PlanStep
			if json.Unmarshal([]byte(opts.PlanStepsJSON), &parsed) == nil {
				steps = parsed
			}
		}
	}
	if !adapters.ArePlanStepsAllFinished(steps) {
		return
	}
	s.liveMu.Lock()
	delete(s.sessionPlans, sessionID)
	s.liveMu.Unlock()
	_ = s.saveSessionPlanSteps(ctx, sessionID, "")
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != clearGen {
		return
	}
	s.emitWireEventAtClearGen(sessionID, clearGen, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		TurnRunning: true,
		PlanJSON:    "[]",
	})
}

func (s *Service) handleLivePlanEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	steps []adapters.PlanStep,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	cloned := slices.Clone(steps)
	s.liveMu.Lock()
	if cloned == nil {
		delete(s.sessionPlans, sessionID)
	} else {
		s.sessionPlans[sessionID] = cloned
	}
	s.liveMu.Unlock()

	raw, err := json.Marshal(cloned)
	if err != nil {
		return
	}
	planJSON := string(raw)
	_ = s.saveSessionPlanSteps(ctx, sessionID, planJSON)

	epoch, _, running, turnClearGen := s.turnWireSnapshot(sessionID, turn)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		TurnRunning: running,
		PlanJSON:    planJSON,
	})
}

func (s *Service) handleLiveCompactionStartEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	turn.mu.Lock()
	if !turn.compacting || turn.compactingStartedAt.IsZero() {
		turn.compactingStartedAt = time.Now().UTC()
	}
	turn.compacting = true
	startedAt := turn.compactingStartedAt
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	turn.mu.Unlock()
	if !running {
		running = s.hasActiveDispatch(sessionID)
	}
	s.claimSessionOwnership(ctx, sessionID, "")
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	compacting := true
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:                chatjournal.WireEventBatch,
		Epoch:               epoch,
		TurnRunning:         running,
		Compacting:          &compacting,
		CompactingStartedAt: chatjournal.FormatTime(startedAt),
	})
}

func isCancelledCompactionReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "cancelled", "canceled", "aborted", "interrupted", "stopped", "failed":
		return true
	default:
		return false
	}
}

func (s *Service) handleLiveCompactionEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	ev adapters.SessionEvent,
) {
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	if ev.IsError || isCancelledCompactionReason(ev.StopReason) {
		turn.mu.Lock()
		turn.compacting = false
		turn.compactingStartedAt = time.Time{}
		epoch := turn.epoch
		running := turn.active && !turn.finished
		turnClearGen := turn.clearGen
		turn.mu.Unlock()
		if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
			return
		}
		compacting := false
		wire := chatjournal.WireEvent{
			Type:        chatjournal.WireEventBatch,
			Epoch:       epoch,
			TurnRunning: running,
			Compacting:  &compacting,
		}
		if note := strings.TrimSpace(ev.Detail); note != "" {
			wire.NoticeText = note
			wire.NoticeLevel = "warning"
		}
		s.emitWireEventAtClearGen(sessionID, turnClearGen, wire)
		s.maybeReleaseSessionOwnership(ctx, sessionID)
		s.maybeRolloverStaleHostedSession(sessionID)
		return
	}
	detail := ev.Detail
	usage := ev.Usage
	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	s.sealProducerTextSegmentUnderToolEmitMu(ctx, sessionID, turn, "")
	turn.mu.Lock()
	turn.compacting = false
	turn.compactingStartedAt = time.Time{}
	tid := turn.turnID
	if turn.finished || !turn.active {
		tid = ""
	}
	epoch := turn.epoch
	running := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	turn.mu.Unlock()

	text := strings.TrimSpace(detail)
	if text == "" {
		text = "Context compacted"
	}
	now := time.Now().UTC()
	itemID := newChatID("cmp")
	payloadBytes, _ := json.Marshal(map[string]any{
		"text":         text,
		"notice":       true,
		"presentation": "compaction",
	})
	payloadJSON := string(payloadBytes)
	if !s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: tid,
		kind: chatjournal.ItemKindStatus, role: "system", lifecycle: "completed",
		payloadJSON: payloadJSON, checkClearGen: true, expectedClearGen: turnClearGen,
	}) {
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	compUsage := usage
	if compUsage == nil {
		compUsage = &adapters.TokenUsage{ResetContext: true}
	} else {
		cp := *compUsage
		cp.ResetContext = true
		compUsage = &cp
	}
	usageJSON, _ := s.applyAndPersistLiveUsageWithOpts(ctx, sessionID, turn, compUsage, true)
	compacting := false
	s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
		Type:             chatjournal.WireEventBatch,
		Epoch:            epoch,
		TurnRunning:      running,
		Compacting:       &compacting,
		ContextUsageJSON: usageJSON,
		Items: []chatjournal.WireItem{{
			ItemID:         itemID,
			Kind:           chatjournal.ItemKindStatus,
			Role:           "system",
			TurnItemID:     tid,
			LifecycleState: "completed",
			Text:           text,
			PayloadJSON:    payloadJSON,
			CreatedAt:      chatjournal.FormatTime(now),
		}},
	})
	s.maybeReleaseSessionOwnership(ctx, sessionID)
	s.maybeRolloverStaleHostedSession(sessionID)
}

func isTransientDiagnosticNotice(text string) bool {
	return len(text) >= len("pruner:") && strings.EqualFold(text[:len("pruner:")], "pruner:")
}

const noticeDedupWindow = 30 * time.Second

func (s *Service) handleLiveNoticeEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	detail string,
	level string,
	transient bool,
) {
	text := strings.TrimSpace(detail)
	if text == "" || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	if isTransientDiagnosticNotice(text) {
		transient = true
	}
	if turn != nil && turn.entry != nil {
		now := time.Now()
		s.liveMu.Lock()
		dup := turn.entry.lastNoticeText == text && now.Sub(turn.entry.lastNoticeAt) < noticeDedupWindow
		if !dup {
			turn.entry.lastNoticeText = text
			turn.entry.lastNoticeAt = now
		}
		s.liveMu.Unlock()
		if dup {
			return
		}
	}
	if transient {
		epoch, _, running, turnClearGen := s.turnWireSnapshot(sessionID, turn)
		if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
			return
		}
		s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
			Type:        chatjournal.WireEventBatch,
			Epoch:       epoch,
			TurnRunning: running,
			NoticeText:  text,
			NoticeLevel: strings.TrimSpace(level),
		})
		return
	}
	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	epoch, tid, running, turnClearGen := s.turnWireSnapshot(sessionID, turn)

	now := time.Now().UTC()
	itemID := newChatID("ntc")
	payloadBytes, _ := json.Marshal(map[string]any{"text": text, "notice": true})
	payloadJSON := string(payloadBytes)
	if !s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: tid,
		kind: chatjournal.ItemKindStatus, role: "system", lifecycle: "completed",
		payloadJSON: payloadJSON, checkClearGen: true, expectedClearGen: turnClearGen,
	}) {
		return
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireBatchAtClearGen(sessionID, epoch, turnClearGen, []chatjournal.WireItem{{
		ItemID:         itemID,
		Kind:           chatjournal.ItemKindStatus,
		Role:           "system",
		TurnItemID:     tid,
		LifecycleState: "completed",
		Text:           text,
		PayloadJSON:    payloadJSON,
		CreatedAt:      chatjournal.FormatTime(now),
	}}, running)
}

func (s *Service) handleLiveTitleEvent(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	rawTitle string,
) {
	title := strings.TrimSpace(rawTitle)
	if title == "" || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return
	}
	epoch, _, running, turnClearGen := s.turnWireSnapshot(sessionID, turn)
	if s.sessionClearGen(sessionID) != turnClearGen {
		return
	}

	persisted := false
	s.sendMu.Lock()
	if !s.isSessionClosed(sessionID) && s.sessionClearGen(sessionID) == turnClearGen {
		sess, err := s.journal.GetSession(ctx, sessionID)
		if err == nil && !isSessionRecordClosed(sess) {
			opts := s.loadSessionOptions(ctx, sessionID)
			if opts.TitleSource != "user" && strings.TrimSpace(sess.Title) != title {
				now := chatjournal.FormatTime(time.Now().UTC())
				if res, uerr := s.db.ExecContext(ctx,
					`UPDATE chat_sessions SET title = ?, updated_at = ?
					 WHERE id = ? AND closed_at IS NULL AND claim_status != 'closed'`,
					title, now, sessionID,
				); uerr == nil {
					if n, _ := res.RowsAffected(); n > 0 {
						_ = s.saveSessionTitleSource(ctx, sessionID, "harness")
						persisted = true
					}
				}
			}
		}
	}
	s.sendMu.Unlock()

	if !persisted || ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitSessionTitleEventAtClearGen(sessionID, epoch, turnClearGen, title, "harness", running)
	if s.opts.OnSessionTitleChanged != nil {
		s.opts.OnSessionTitleChanged(sessionID, title, "harness")
	}
}

func isSwarmToolName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" {
		return false
	}
	switch low {
	case "swarm", "post_message", "read_board", "swarm_wait":
		return true
	}
	return strings.Contains(low, "swarm")
}

func (s *Service) handleLiveToolEvent(ctx context.Context, sessionID string, turn *liveTurnState, ev adapters.SessionEvent) {
	if isSwarmToolName(ev.ToolName) && s.opts.OnSwarmToolObserved != nil {
		go s.opts.OnSwarmToolObserved(sessionID)
	}
	itemID := strings.TrimSpace(ev.ItemID)
	if itemID == "" {
		itemID = newChatID("tool")
	}
	prodID := strings.TrimSpace(ev.ProducerAgentID)
	parentRef := strings.TrimSpace(ev.ProducerParentRef)
	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()

	s.sealProducerTextSegmentUnderToolEmitMu(ctx, sessionID, turn, prodID)

	now := time.Now().UTC()
	turn.mu.Lock()
	if (prodID == "" && turn.finished) || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		turn.mu.Unlock()
		return
	}
	if prodID == "" {
		turn.active = true
		if turn.startedAt.IsZero() {
			turn.startedAt = now
		}
	}
	if turn.tools == nil {
		turn.tools = make(map[string]*liveToolState)
	}
	ts, ok := turn.tools[itemID]
	if ok && (ts.lifecycle == "completed" || ts.lifecycle == "failed" || ts.lifecycle == "cancelled") {
		turn.mu.Unlock()
		return
	}
	if !ok {
		ts = &liveToolState{
			itemID:            itemID,
			producerAgentID:   prodID,
			producerParentRef: parentRef,
			toolName:          ev.ToolName,
			lifecycle:         "running",
			startedAt:         now,
		}
		turn.tools[itemID] = ts
		turn.order = append(turn.order, liveTurnOrderEntry{
			kind:   liveItemTool,
			itemID: itemID,
			tool:   ts,
		})
	} else {
		if ts.producerAgentID == "" && prodID != "" {
			ts.producerAgentID = prodID
		}
		if ts.producerParentRef == "" && parentRef != "" {
			ts.producerParentRef = parentRef
		}
	}
	if name := strings.TrimSpace(ev.ToolName); name != "" {
		ts.toolName = name
	}
	hasStructuredUpdate := false
	if len(ev.RawInput) > 0 {
		ts.rawInput = bytes.Clone(ev.RawInput)
		hasStructuredUpdate = true
	}
	if len(ev.RawOutput) > 0 {
		ts.rawOutput = bytes.Clone(ev.RawOutput)
		if ev.Kind == adapters.EventToolEnd || (ev.Delta == "" && !ev.ReplaceOutput) {
			hasStructuredUpdate = true
		}
	}
	if fp := strings.TrimSpace(ev.FilePath); fp != "" {
		ts.filePath = fp
		hasStructuredUpdate = true
	}
	if ev.DiffPatch != "" {
		ts.diffPatch = ev.DiffPatch
		ts.hasDiff = true
		hasStructuredUpdate = true
	}
	if ev.Added > 0 || ev.Removed > 0 {
		if ts.added != ev.Added || ts.removed != ev.Removed {
			ts.added = ev.Added
			ts.removed = ev.Removed
			hasStructuredUpdate = true
		}
	}
	if ev.ExitCode != nil {
		code := *ev.ExitCode
		ts.exitCode = &code
		if code != 0 {
			ts.isError = true
		}
		hasStructuredUpdate = true
	}
	if ev.IsError {
		ts.isError = true
	}
	if ev.ReplaceOutput {
		ts.output.Reset()
		appendCappedStreamText(&ts.output, ev.Delta)
		ts.outputReplaced = true
	} else if ev.Delta != "" {
		appendCappedStreamText(&ts.output, ev.Delta)
	}
	if ev.Kind == adapters.EventToolUpdate && ok && !hasStructuredUpdate && !ev.IsError && ev.Delta != "" && !ev.ReplaceOutput {
		tid := turn.turnID
		epoch := turn.epoch
		turnClearGen := turn.clearGen
		turn.mu.Unlock()
		if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
			return
		}
		_ = s.publishStreamText(ctx, sessionID, epoch, itemID, chatjournal.ItemKindToolCall, "tool", tid, ev.Delta, true, false)
		return
	}
	if ev.Kind == adapters.EventToolEnd {
		if finalText := extractRawOutputText(ev.RawOutput); finalText != "" {
			if ts.output.Len() == 0 || ts.outputReplaced ||
				strings.Contains(ts.output.String(), chatjournal.StreamTruncationMarker) {
				ts.output.Reset()
				appendCappedStreamText(&ts.output, finalText)
			}
		}
		ts.completedAt = now
		if ts.isError {
			ts.lifecycle = "failed"
		} else {
			ts.lifecycle = "completed"
			if ts.diffPatch == "" {
				if fp, dp, add, rem := adapters.ExtractToolOutputDiff(ts.filePath, ts.rawOutput); dp != "" {
					if ts.filePath == "" {
						ts.filePath = fp
					}
					ts.diffPatch = dp
					ts.hasDiff = true
					if add > 0 || rem > 0 {
						ts.added, ts.removed = add, rem
					}
				} else if fp, dp, add, rem := adapters.ExtractToolInputDiff(ts.toolName, ts.filePath, ts.rawInput); dp != "" {
					if ts.filePath == "" {
						ts.filePath = fp
					}
					ts.diffPatch = dp
					ts.hasDiff = true
					if add > 0 || rem > 0 {
						ts.added, ts.removed = add, rem
					}
				}
			}
		}
	}
	outText := ts.output.String()
	toolName := ts.toolName
	tsProdID := ts.producerAgentID
	tsParentRef := ts.producerParentRef
	rawInput := bytes.Clone(ts.rawInput)
	rawOutput := bytes.Clone(ts.rawOutput)
	filePath := ts.filePath
	diffPatch := ts.diffPatch
	added := ts.added
	removed := ts.removed
	var exitCode *int
	if ts.exitCode != nil {
		code := *ts.exitCode
		exitCode = &code
	}
	isErr := ts.isError
	lifecycle := ts.lifecycle
	startedAt := ts.startedAt
	completedAt := ts.completedAt
	tid := turn.turnID
	epoch := turn.epoch
	turnRunning := turn.active && !turn.finished
	turnClearGen := turn.clearGen
	isNewTool := !ok
	turn.mu.Unlock()

	durMs := durationMillis(startedAt, completedAt)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	if ev.Kind != adapters.EventToolEnd {
		var streamPayload string
		if isNewTool || ev.Kind == adapters.EventToolStart || hasStructuredUpdate || ev.IsError {
			streamPayload = encodeToolPayloadForWire(toolPayloadInput{
				toolName:   toolName,
				rawInput:   rawInput,
				filePath:   filePath,
				diffPatch:  diffPatch,
				added:      added,
				removed:    removed,
				exitCode:   exitCode,
				isError:    isErr,
				lifecycle:  lifecycle,
				durationMs: durMs,
			}).payloadJSON
		}
		s.setStreamToolMeta(sessionID, epoch, itemID, streamItemMeta{
			kind:              chatjournal.ItemKindToolCall,
			role:              "tool",
			producerAgentID:   tsProdID,
			producerParentRef: tsParentRef,
			turnItemID:        tid,
			toolName:          toolName,
			rawInput:          rawInput,
			filePath:          filePath,
			diffPatch:         diffPatch,
			added:             added,
			removed:           removed,
			exitCode:          exitCode,
			isError:           isErr,
			lifecycle:         lifecycle,
			payloadJSON:       streamPayload,
			createdAt:         chatjournal.FormatTime(startedAt),
			metaDirty:         hasStructuredUpdate || ev.IsError,
		})
		if (ev.ReplaceOutput || ev.Delta != "") && (ev.Kind == adapters.EventToolUpdate || ev.Kind == adapters.EventToolStart) {
			text := ev.Delta
			if ev.ReplaceOutput {
				text = outText
			}
			pubErr := s.publishStreamText(ctx, sessionID, epoch, itemID, chatjournal.ItemKindToolCall, "tool", tid, text, true, ev.ReplaceOutput)
			if ctx.Err() != nil || s.isSessionClosed(sessionID) {
				return
			}
			if ev.Kind == adapters.EventToolUpdate && !hasStructuredUpdate && !ev.IsError {
				return
			}
			if pubErr == nil {
				s.FlushStream(sessionID)
				return
			}
		} else {
			s.protectStreamItem(sessionID, epoch, itemID)
		}
		if hasStructuredUpdate || ev.Delta != "" || ev.ReplaceOutput || ev.IsError {
			s.FlushStream(sessionID)
		}
		if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
			return
		}
		s.emitWireBatchAtClearGen(sessionID, epoch, turnClearGen, []chatjournal.WireItem{{
			ItemID:            itemID,
			Kind:              chatjournal.ItemKindToolCall,
			Role:              "tool",
			ProducerAgentID:   tsProdID,
			ProducerParentRef: tsParentRef,
			TurnItemID:        tid,
			LifecycleState:    lifecycle,
			Text:              toolName,
			OutputHead:        outText,
			ToolName:          toolName,
			RawInput:          rawInput,
			FilePath:          filePath,
			DiffPatch:         diffPatch,
			Added:             added,
			Removed:           removed,
			ExitCode:          exitCode,
			IsError:           isErr,
			DurationMs:        durMs,
			PayloadJSON:       streamPayload,
			CreatedAt:         chatjournal.FormatTime(startedAt),
			UpdatedAt:         chatjournal.FormatTime(completedAt),
		}}, turnRunning)
		return
	}

	enc := encodeToolPayloadForStorage(toolPayloadInput{
		toolName:   toolName,
		rawInput:   rawInput,
		rawOutput:  rawOutput,
		output:     outText,
		filePath:   filePath,
		diffPatch:  diffPatch,
		added:      added,
		removed:    removed,
		exitCode:   exitCode,
		isError:    isErr,
		lifecycle:  lifecycle,
		durationMs: durMs,
	})
	if tsProdID == "" && turn.entry != nil {
		toolOutBytes := int64(len(outText))
		if toolOutBytes == 0 {
			toolOutBytes = int64(len(enc.previewOutput))
		}
		if toolOutBytes == 0 {
			toolOutBytes = int64(len(rawOutput))
		}
		if toolOutBytes > 0 {
			s.liveMu.Lock()
			if turn.entry.freshSession && !turn.entry.firstReqBaselineDone {
				turn.entry.firstReqCompletedToolB += toolOutBytes
			}
			s.liveMu.Unlock()
		}
	}
	s.forgetStreamItems(sessionID, itemID)
	s.FlushStream(sessionID)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	if !s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: tid,
		kind: chatjournal.ItemKindToolCall, role: "tool",
		producerAgentID: tsProdID, producerParentRef: tsParentRef,
		lifecycle: lifecycle, payloadJSON: enc.payloadJSON, outputBlob: enc.outputBlob,
		checkClearGen: true, expectedClearGen: turnClearGen,
	}) {
		return
	}
	turn.mu.Lock()
	ts.persisted = true
	ts.output.Reset()
	ts.rawInput = nil
	ts.rawOutput = nil
	ts.diffPatch = ""
	turn.mu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return
	}
	s.emitWireBatchAtClearGen(sessionID, epoch, turnClearGen, []chatjournal.WireItem{buildToolWireItem(toolWireMeta{
		itemID:            itemID,
		turnID:            tid,
		producerAgentID:   tsProdID,
		producerParentRef: tsParentRef,
		toolName:          toolName,
		filePath:          filePath,
		added:             added,
		removed:           removed,
		exitCode:          exitCode,
		isError:           isErr,
		lifecycle:         lifecycle,
		durationMs:        durMs,
		startedAt:         startedAt,
		completedAt:       completedAt,
	}, enc, false)}, turnRunning)
}

func (s *Service) completeLiveTurn(ctx context.Context, sessionID string, turn *liveTurnState) {
	if turn != nil {
		turn.mu.Lock()
		lastU := turn.lastUsage
		epoch := turn.epoch
		turnClearGen := turn.clearGen
		var outTok int64
		var turnCum bool
		if lastU != nil {
			outTok = lastU.OutputTokens
			turnCum = lastU.TurnCumulative
		}
		tps, kind := estimateSpeedForUsage(&turn.speed, outTok, false, turnCum)
		turn.mu.Unlock()
		if isFinitePositive(tps) && lastU != nil &&
			(!isFinitePositive(lastU.OutputTokensPerSec) || lastU.OutputSpeedKind == "live") {
			updated := *lastU
			updated.OutputTokensPerSec = tps
			updated.OutputSpeedKind = kind
			if turn.entry != nil {
				s.liveMu.Lock()
				turn.entry.lastOutputTPS = tps
				turn.entry.lastSpeedKind = kind
				s.liveMu.Unlock()
			}
			if usageJSON := s.persistMergedUsage(ctx, sessionID, turn, updated); usageJSON != "" &&
				ctx.Err() == nil && !s.isSessionClosed(sessionID) && s.sessionClearGen(sessionID) == turnClearGen {
				s.emitWireEventAtClearGen(sessionID, turnClearGen, chatjournal.WireEvent{
					Type:             chatjournal.WireEventBatch,
					Epoch:            epoch,
					TurnRunning:      true,
					ContextUsageJSON: usageJSON,
				})
			}
		}
	}
	turn.mu.Lock()
	epoch := turn.epoch
	turn.mu.Unlock()
	if s.finalizeLiveTurn(ctx, sessionID, turn, "completed", "") {
		s.maybeRolloverStaleHostedSession(sessionID)
		s.tryDrainNextQueued(ctx, sessionID, epoch)
		s.maybeReleaseSessionOwnership(ctx, sessionID)
	}
}

func (s *Service) recordLiveTurnFailure(ctx context.Context, sessionID string, turn *liveTurnState, reason string) {
	s.finalizeLiveTurn(ctx, sessionID, turn, "failed", reason)
	s.maybeReleaseSessionOwnership(ctx, sessionID)
	s.maybeRolloverStaleHostedSession(sessionID)
}

func (s *Service) finalizeLiveTurn(
	ctx context.Context,
	sessionID string,
	turn *liveTurnState,
	outcome, failureReason string,
) bool {
	if turn == nil || ctx.Err() != nil || s.isSessionClosed(sessionID) {
		return false
	}
	type itemSnap struct {
		kind              liveTurnItemKind
		itemID            string
		role              string
		producerAgentID   string
		producerParentRef string
		text              string
		toolName          string
		rawInput          json.RawMessage
		rawOutput         json.RawMessage
		filePath          string
		diffPatch         string
		added             int
		removed           int
		exitCode          *int
		isError           bool
		output            string
		lifecycle         string
		wasOpen           bool
		persisted         bool
		startedAt         time.Time
		completedAt       time.Time
	}

	now := time.Now().UTC()
	turn.toolEmitMu.Lock()
	defer turn.toolEmitMu.Unlock()
	curClearGen := s.sessionClearGen(sessionID)
	turn.mu.Lock()
	turnClearGen := turn.clearGen
	if turn.finished || curClearGen != turnClearGen {
		turn.mu.Unlock()
		return false
	}
	turn.finished = true
	turn.active = false
	turn.compacting = false
	turn.compactingStartedAt = time.Time{}
	if outcome == "cancelled" {
		turn.stopped = true
	}
	clear(turn.activeText)
	if turn.startedAt.IsZero() {
		turn.startedAt = now
	}
	tid := turn.turnID
	epoch := turn.epoch
	userMsgID := turn.userMessageID
	startedAt := turn.startedAt

	snaps := make([]itemSnap, 0, len(turn.order))
	forgetIDs := make([]string, 0, len(turn.order))
	toolCount := 0
	errorCount := 0
	totalAdded := 0
	totalRemoved := 0
	var diffFiles []string
	diffFileSeen := make(map[string]struct{})

	for _, ent := range turn.order {
		forgetIDs = append(forgetIDs, ent.itemID)
		if ent.segment != nil {
			seg := ent.segment
			wasOpen := seg.lifecycle == "" || seg.lifecycle == "running"
			lc := seg.lifecycle
			completedAt := seg.completedAt
			if wasOpen {
				lc = outcome
				completedAt = now
				seg.lifecycle = lc
				seg.completedAt = now
			}
			if !seg.persisted || wasOpen {
				snaps = append(snaps, itemSnap{
					kind:              ent.kind,
					itemID:            seg.itemID,
					role:              seg.role,
					producerAgentID:   seg.producerAgentID,
					producerParentRef: seg.producerParentRef,
					text:              seg.buf.String(),
					lifecycle:         lc,
					wasOpen:           wasOpen,
					persisted:         seg.persisted,
					startedAt:         seg.startedAt,
					completedAt:       completedAt,
				})
			}
			continue
		}
		if ent.tool != nil {
			ts := ent.tool
			isTopLevel := ts.producerAgentID == ""
			if isTopLevel {
				toolCount++
			}
			wasOpen := ts.lifecycle == "" || ts.lifecycle == "running"
			lc := ts.lifecycle
			completedAt := ts.completedAt
			if wasOpen {
				if ts.isError {
					lc = "failed"
				} else if outcome == "completed" {
					lc = "completed"
				} else {
					lc = outcome
				}
				completedAt = now
				ts.lifecycle = lc
				ts.completedAt = now
			}
			if isTopLevel {
				if ts.isError || lc == "failed" {
					errorCount++
				}
				totalAdded += ts.added
				totalRemoved += ts.removed
				if ts.filePath != "" && (ts.hasDiff || ts.diffPatch != "" || ts.added > 0 || ts.removed > 0) {
					if _, seen := diffFileSeen[ts.filePath]; !seen {
						diffFileSeen[ts.filePath] = struct{}{}
						diffFiles = append(diffFiles, ts.filePath)
					}
				}
			}
			if !ts.persisted || wasOpen {
				var exitCode *int
				if ts.exitCode != nil {
					c := *ts.exitCode
					exitCode = &c
				}
				snaps = append(snaps, itemSnap{
					kind:              liveItemTool,
					itemID:            ts.itemID,
					role:              "tool",
					producerAgentID:   ts.producerAgentID,
					producerParentRef: ts.producerParentRef,
					toolName:          ts.toolName,
					rawInput:          bytes.Clone(ts.rawInput),
					rawOutput:         bytes.Clone(ts.rawOutput),
					filePath:          ts.filePath,
					diffPatch:         ts.diffPatch,
					added:             ts.added,
					removed:           ts.removed,
					exitCode:          exitCode,
					isError:           ts.isError,
					output:            ts.output.String(),
					lifecycle:         lc,
					wasOpen:           wasOpen,
					persisted:         ts.persisted,
					startedAt:         ts.startedAt,
					completedAt:       completedAt,
				})
			}
		}
	}
	turn.order = nil
	clear(turn.tools)
	turn.mu.Unlock()

	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return false
	}
	var blankIDs []string
	for _, snap := range snaps {
		if (snap.kind == liveItemReasoning || snap.kind == liveItemAssistant) && strings.TrimSpace(snap.text) == "" {
			blankIDs = append(blankIDs, snap.itemID)
		}
	}
	if len(blankIDs) > 0 {
		s.forgetStreamItems(sessionID, blankIDs...)
	}
	s.FlushStream(sessionID)
	s.forgetStreamItems(sessionID, forgetIDs...)
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return false
	}

	pendingReqs := make([]persistItemReq, 0, len(snaps)+2)
	terminalWire := make([]chatjournal.WireItem, 0, len(snaps)+2)
	for _, snap := range snaps {
		if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
			return false
		}
		durMs := durationMillis(snap.startedAt, snap.completedAt)
		if snap.kind == liveItemReasoning || snap.kind == liveItemAssistant {
			if strings.TrimSpace(snap.text) == "" {
				continue
			}
			payloadJSON := encodeSegmentPayload(snap.text, snap.startedAt, snap.completedAt, durMs)
			if !snap.persisted {
				pendingReqs = append(pendingReqs, persistItemReq{
					sessionID: sessionID, epoch: epoch, itemID: snap.itemID, turnID: tid,
					kind: chatjournal.ItemKindMessage, role: snap.role,
					producerAgentID: snap.producerAgentID, producerParentRef: snap.producerParentRef,
					lifecycle: snap.lifecycle, payloadJSON: payloadJSON,
					checkClearGen: true, expectedClearGen: turnClearGen,
				})
			}
			if snap.wasOpen {
				terminalWire = append(terminalWire, chatjournal.WireItem{
					ItemID:            snap.itemID,
					Kind:              chatjournal.ItemKindMessage,
					Role:              snap.role,
					ProducerAgentID:   snap.producerAgentID,
					ProducerParentRef: snap.producerParentRef,
					TurnItemID:        tid,
					LifecycleState:    snap.lifecycle,
					Text:              snap.text,
					DurationMs:        durMs,
					PayloadJSON:       payloadJSON,
					CreatedAt:         chatjournal.FormatTime(snap.startedAt),
					UpdatedAt:         chatjournal.FormatTime(snap.completedAt),
				})
			}
			continue
		}
		if strings.TrimSpace(snap.toolName) == "" && strings.TrimSpace(snap.output) == "" &&
			len(snap.rawInput) == 0 && len(snap.rawOutput) == 0 {
			continue
		}
		enc := encodeToolPayloadForStorage(toolPayloadInput{
			toolName:   snap.toolName,
			rawInput:   snap.rawInput,
			rawOutput:  snap.rawOutput,
			output:     snap.output,
			filePath:   snap.filePath,
			diffPatch:  snap.diffPatch,
			added:      snap.added,
			removed:    snap.removed,
			exitCode:   snap.exitCode,
			isError:    snap.isError,
			lifecycle:  snap.lifecycle,
			durationMs: durMs,
		})
		if !snap.persisted {
			pendingReqs = append(pendingReqs, persistItemReq{
				sessionID: sessionID, epoch: epoch, itemID: snap.itemID, turnID: tid,
				kind: chatjournal.ItemKindToolCall, role: "tool",
				producerAgentID: snap.producerAgentID, producerParentRef: snap.producerParentRef,
				lifecycle: snap.lifecycle, payloadJSON: enc.payloadJSON, outputBlob: enc.outputBlob,
				checkClearGen: true, expectedClearGen: turnClearGen,
			})
		}
		if snap.wasOpen {
			terminalWire = append(terminalWire, buildToolWireItem(toolWireMeta{
				itemID:            snap.itemID,
				turnID:            tid,
				producerAgentID:   snap.producerAgentID,
				producerParentRef: snap.producerParentRef,
				toolName:          snap.toolName,
				filePath:          snap.filePath,
				added:             snap.added,
				removed:           snap.removed,
				exitCode:          snap.exitCode,
				isError:           snap.isError,
				lifecycle:         snap.lifecycle,
				durationMs:        durMs,
				startedAt:         snap.startedAt,
				completedAt:       snap.completedAt,
			}, enc, false))
		}
	}

	if outcome == "failed" && strings.TrimSpace(failureReason) != "" {
		errItemID := newChatID("err")
		pendingReqs = append(pendingReqs, persistItemReq{
			sessionID: sessionID, epoch: epoch, itemID: errItemID, turnID: tid,
			kind: chatjournal.ItemKindStatus, role: "system", lifecycle: "failed",
			payloadJSON:   encodeTextPayload(failureReason),
			checkClearGen: true, expectedClearGen: turnClearGen,
		})
		terminalWire = append(terminalWire, chatjournal.WireItem{
			ItemID:         errItemID,
			Kind:           chatjournal.ItemKindStatus,
			Role:           "system",
			TurnItemID:     tid,
			LifecycleState: "failed",
			Text:           failureReason,
			CreatedAt:      chatjournal.FormatTime(now),
		})
	}

	turnDurMs := durationMillis(startedAt, now)
	turnPayload := encodeTurnPayload(tid, userMsgID, startedAt, now, outcome, toolCount, errorCount, totalAdded, totalRemoved, diffFiles)
	pendingReqs = append(pendingReqs, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: tid, turnID: tid,
		kind: chatjournal.ItemKindTurn, lifecycle: outcome, payloadJSON: turnPayload,
		checkClearGen: true, expectedClearGen: turnClearGen,
	})
	if !s.persistItems(ctx, pendingReqs) && s.sessionClearGen(sessionID) != turnClearGen {
		return false
	}
	terminalWire = append(terminalWire, chatjournal.WireItem{
		ItemID:         tid,
		Kind:           chatjournal.ItemKindTurn,
		TurnItemID:     tid,
		LifecycleState: outcome,
		Added:          totalAdded,
		Removed:        totalRemoved,
		DurationMs:     turnDurMs,
		PayloadJSON:    turnPayload,
		CreatedAt:      chatjournal.FormatTime(startedAt),
		UpdatedAt:      chatjournal.FormatTime(now),
	})

	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return false
	}
	var flushUsageJSON string
	var flushUsage adapters.TokenUsage
	if turn.entry != nil {
		s.liveMu.Lock()
		if turn.entry.lastUsageJSON != "" && turn.entry.lastUsageJSON != turn.entry.lastPersistedUsageJSON {
			flushUsageJSON = turn.entry.lastUsageJSON
		}
		s.liveMu.Unlock()
		if flushUsageJSON != "" {
			turn.mu.Lock()
			if turn.lastUsage != nil {
				flushUsage = *turn.lastUsage
			}
			turn.mu.Unlock()
		}
	}
	if err := s.clearActiveTurnStateAndFlushUsage(ctx, sessionID, tid, flushUsageJSON); err == nil && flushUsageJSON != "" && turn.entry != nil {
		s.liveMu.Lock()
		turn.entry.lastPersistedUsage = flushUsage
		turn.entry.lastPersistedUsageJSON = flushUsageJSON
		turn.entry.lastPersistedUsageAt = time.Now()
		s.liveMu.Unlock()
	}
	if outcome == "completed" && userMsgID != "" {
		s.setSubmissionDispatchState(ctx, sessionID, epoch, userMsgID, "accepted")
	}
	if live, _ := s.currentLiveSession(sessionID); live != nil {
		if pid := strings.TrimSpace(live.SessionID()); pid != "" && s.sessionClearGen(sessionID) == turnClearGen {
			s.updateProviderSessionID(ctx, sessionID, pid)
		}
	}
	if ctx.Err() != nil || s.isSessionClosed(sessionID) || s.sessionClearGen(sessionID) != turnClearGen {
		return false
	}
	s.emitWireBatchAtClearGen(sessionID, epoch, turnClearGen, terminalWire, s.isTurnRunning(sessionID))
	if outcome == "completed" {
		turn.mu.Lock()
		if turn.finished && !turn.active && !turn.stopped && turn.turnID == tid {
			s.liveMu.Lock()
			turn.completed = true
			s.liveMu.Unlock()
		}
		turn.mu.Unlock()
	}
	if s.opts.OnTurnFinalized != nil {
		s.opts.OnTurnFinalized()
	}
	return true
}

// PersistItem records a single journal item for an open chat session, flushing
// any buffered streaming deltas before the upsert runs.
func (s *Service) PersistItem(
	ctx context.Context,
	sessionID, epoch, itemID, turnID string,
	kind chatjournal.ItemKind,
	role, lifecycle, text string,
) {
	s.PersistItemPayload(ctx, sessionID, epoch, itemID, turnID, kind, role, lifecycle, encodeTextPayload(text))
}

type persistItemReq struct {
	sessionID         string
	epoch             string
	itemID            string
	turnID            string
	kind              chatjournal.ItemKind
	role              string
	producerAgentID   string
	producerParentRef string
	lifecycle         string
	payloadJSON       string
	outputBlob        []byte
	checkClearGen     bool
	expectedClearGen  uint64
}

// PersistItemPayload records a single journal item with an already-encoded JSON
// payload for an open chat session, flushing buffered deltas first.
func (s *Service) PersistItemPayload(
	ctx context.Context,
	sessionID, epoch, itemID, turnID string,
	kind chatjournal.ItemKind,
	role, lifecycle, payloadJSON string,
) {
	s.persistItem(ctx, persistItemReq{
		sessionID: sessionID, epoch: epoch, itemID: itemID, turnID: turnID,
		kind: kind, role: role, lifecycle: lifecycle, payloadJSON: payloadJSON,
	})
}

func (s *Service) persistItem(ctx context.Context, req persistItemReq) bool {
	return s.persistItems(ctx, []persistItemReq{req})
}

func (s *Service) persistItems(ctx context.Context, reqs []persistItemReq) bool {
	if len(reqs) == 0 || ctx.Err() != nil {
		return false
	}
	first := reqs[0]
	if s.isSessionClosed(first.sessionID) {
		return false
	}
	if first.checkClearGen && s.sessionClearGen(first.sessionID) != first.expectedClearGen {
		return false
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if ctx.Err() != nil || s.isSessionClosed(first.sessionID) {
		return false
	}
	if first.checkClearGen && s.sessionClearGen(first.sessionID) != first.expectedClearGen {
		return false
	}
	sess, err := s.journal.GetSession(ctx, first.sessionID)
	if err != nil || isSessionRecordClosed(sess) {
		return false
	}
	st, err := s.journal.GetState(ctx, first.sessionID)
	if err != nil {
		return false
	}
	nextSeq := st.LastSequence
	items := make([]chatjournal.Item, 0, len(reqs))
	for _, req := range reqs {
		if strings.TrimSpace(req.payloadJSON) == "" {
			continue
		}
		if req.checkClearGen && s.sessionClearGen(req.sessionID) != req.expectedClearGen {
			return false
		}
		epoch := req.epoch
		if epoch == "" {
			epoch = st.Epoch
		}
		nextSeq++
		items = append(items, chatjournal.Item{
			SessionID:         req.sessionID,
			Epoch:             epoch,
			ItemID:            req.itemID,
			Ordinal:           nextSeq,
			Revision:          1,
			Sequence:          nextSeq,
			TurnItemID:        req.turnID,
			Kind:              req.kind,
			Role:              req.role,
			ProducerAgentID:   strings.TrimSpace(req.producerAgentID),
			ProducerParentRef: strings.TrimSpace(req.producerParentRef),
			LifecycleState:    req.lifecycle,
			PayloadJSON:       req.payloadJSON,
			OutputBlob:        req.outputBlob,
		})
	}
	if len(items) == 0 {
		return false
	}
	return s.journal.UpsertItems(ctx, items) == nil
}

func durationMillis(startedAt, completedAt time.Time) int64 {
	if startedAt.IsZero() || completedAt.IsZero() {
		return 0
	}
	d := completedAt.Sub(startedAt).Milliseconds()
	if d < 0 {
		return 0
	}
	return d
}

func encodeSegmentPayload(text string, startedAt, completedAt time.Time, durationMs int64) string {
	payload := struct {
		Text        string `json:"text"`
		StartedAt   string `json:"startedAt,omitempty"`
		CompletedAt string `json:"completedAt,omitempty"`
		DurationMs  int64  `json:"durationMs,omitempty"`
	}{
		Text:        text,
		StartedAt:   chatjournal.FormatTime(startedAt),
		CompletedAt: chatjournal.FormatTime(completedAt),
		DurationMs:  durationMs,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func encodeTurnPayload(
	turnID, userItemID string,
	startedAt, completedAt time.Time,
	outcome string,
	toolCount, errorCount, added, removed int,
	files []string,
) string {
	payload := struct {
		TurnID      string   `json:"turnID"`
		UserItemID  string   `json:"userItemId,omitempty"`
		StartedAt   string   `json:"startedAt,omitempty"`
		CompletedAt string   `json:"completedAt,omitempty"`
		DurationMs  int64    `json:"durationMs,omitempty"`
		Outcome     string   `json:"outcome,omitempty"`
		ToolCount   int      `json:"toolCount,omitempty"`
		ErrorCount  int      `json:"errorCount,omitempty"`
		Added       int      `json:"added,omitempty"`
		Removed     int      `json:"removed,omitempty"`
		Files       []string `json:"files,omitempty"`
	}{
		TurnID:      turnID,
		UserItemID:  userItemID,
		StartedAt:   chatjournal.FormatTime(startedAt),
		CompletedAt: chatjournal.FormatTime(completedAt),
		DurationMs:  durationMillis(startedAt, completedAt),
		Outcome:     outcome,
		ToolCount:   toolCount,
		ErrorCount:  errorCount,
		Added:       added,
		Removed:     removed,
		Files:       files,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func extractRawOutputText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return str
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) == nil {
		for _, k := range []string{"combinedOutput", "output", "text", "content"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		if arr, ok := m["content"].([]any); ok {
			if text := extractTextBlockSlice(arr); text != "" {
				return text
			}
		}
		stdout, _ := m["stdout"].(string)
		stderr, _ := m["stderr"].(string)
		if strings.TrimSpace(stdout) != "" && strings.TrimSpace(stderr) != "" {
			return stdout + "\n" + stderr
		}
		if strings.TrimSpace(stdout) != "" {
			return stdout
		}
		if strings.TrimSpace(stderr) != "" {
			return stderr
		}
		for _, k := range []string{"error", "message"} {
			if v, ok := m[k].(string); ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
		return ""
	}
	var blocks []map[string]any
	if json.Unmarshal(raw, &blocks) == nil {
		var parts []string
		for _, blk := range blocks {
			if v, ok := blk["text"].(string); ok && strings.TrimSpace(v) != "" {
				parts = append(parts, v)
			} else if inner, ok := blk["content"].(map[string]any); ok {
				if v, ok := inner["text"].(string); ok && strings.TrimSpace(v) != "" {
					parts = append(parts, v)
				}
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func extractTextBlockSlice(arr []any) string {
	var parts []string
	for _, elem := range arr {
		blk, ok := elem.(map[string]any)
		if !ok {
			continue
		}
		if v, ok := blk["text"].(string); ok && strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		} else if inner, ok := blk["content"].(map[string]any); ok {
			if v, ok := inner["text"].(string); ok && strings.TrimSpace(v) != "" {
				parts = append(parts, v)
			}
		}
	}
	return strings.Join(parts, "\n")
}

const (
	maxToolTextDuplicateBytes = 256
	maxInlineToolOutputBytes  = 32 * 1024
	toolPreviewHeadBytes      = 6 * 1024
	toolPreviewTailBytes      = 2 * 1024
	maxInlineToolInputBytes   = 32 * 1024
	maxInlineToolDiffBytes    = 32 * 1024
	toolInputPreviewHeadBytes = 6 * 1024
	toolInputPreviewTailBytes = 2 * 1024
	maxRawOutputBase64Bytes   = 4 * 1024
)

func truncateToolOutputHeadTail(s string, headBytes, tailBytes int) string {
	if len(s) <= headBytes+tailBytes {
		return s
	}
	head := chatjournal.TruncateUTF8(s, headBytes)
	if nl := strings.LastIndexByte(head, '\n'); nl > headBytes/2 {
		head = head[:nl]
	}
	tailStart := len(s) - tailBytes
	if tailStart < len(head) {
		tailStart = len(head)
	}
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	tail := s[tailStart:]
	if nl := strings.IndexByte(tail, '\n'); nl >= 0 && nl < len(tail)/2 {
		tail = tail[nl+1:]
	}
	omitted := len(s) - len(head) - len(tail)
	if omitted <= 0 {
		return s
	}
	return fmt.Sprintf("%s\n... [%d bytes truncated] ...\n%s", head, omitted, tail)
}

func sanitizeRawOutputValue(v any, keyHint string, depth int) (any, bool) {
	return sanitizeToolJSONValue(v, keyHint, depth, maxInlineToolOutputBytes, toolPreviewHeadBytes, toolPreviewTailBytes)
}

func sanitizeToolJSONValue(v any, keyHint string, depth, maxBytes, headBytes, tailBytes int) (any, bool) {
	if depth > 6 {
		return v, false
	}
	switch tv := v.(type) {
	case string:
		lowKey := strings.ToLower(keyHint)
		if ((lowKey == "data" || lowKey == "base64" || lowKey == "image" || lowKey == "image_data") ||
			(strings.HasPrefix(tv, "data:") && strings.Contains(tv[:min(len(tv), 64)], ";base64,"))) &&
			len(tv) > maxRawOutputBase64Bytes {
			return "[omitted base64 payload]", true
		}
		if len(tv) > maxBytes {
			return truncateToolOutputHeadTail(tv, headBytes, tailBytes), true
		}
		return v, false
	case []any:
		changed := false
		for i, elem := range tv {
			if nv, ch := sanitizeToolJSONValue(elem, "", depth+1, maxBytes, headBytes, tailBytes); ch {
				tv[i] = nv
				changed = true
			}
		}
		return tv, changed
	case map[string]any:
		changed := false
		for k, elem := range tv {
			if nv, ch := sanitizeToolJSONValue(elem, k, depth+1, maxBytes, headBytes, tailBytes); ch {
				tv[k] = nv
				changed = true
			}
		}
		return tv, changed
	default:
		return v, false
	}
}

func isRedundantOutputText(s, effectiveOutput string) bool {
	if effectiveOutput == "" {
		return false
	}
	if s == effectiveOutput || strings.TrimSpace(s) == strings.TrimSpace(effectiveOutput) {
		return true
	}
	return len(s) > maxToolTextDuplicateBytes && strings.Contains(effectiveOutput, s)
}

func isPureTextBlockMap(blk map[string]any) (string, bool) {
	textVal, ok := blk["text"].(string)
	if !ok {
		return "", false
	}
	for k := range blk {
		if k != "type" && k != "text" {
			return "", false
		}
	}
	return textVal, true
}

func compactRawToolOutput(raw json.RawMessage, effectiveOutput, diffPatch string) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var s string
	if json.Unmarshal(trimmed, &s) == nil {
		if isRedundantOutputText(s, effectiveOutput) || len(s) > maxInlineToolOutputBytes {
			return nil
		}
		return bytes.Clone(trimmed)
	}
	var arr []any
	if json.Unmarshal(trimmed, &arr) == nil {
		if effectiveOutput != "" {
			allPureText := len(arr) > 0
			for _, elem := range arr {
				blk, ok := elem.(map[string]any)
				if !ok {
					if _, isStr := elem.(string); !isStr {
						allPureText = false
						break
					}
					continue
				}
				if _, pure := isPureTextBlockMap(blk); !pure {
					allPureText = false
					break
				}
			}
			if allPureText && isRedundantOutputText(extractTextBlockSlice(arr), effectiveOutput) {
				return nil
			}
		}
		sanitized, changed := sanitizeRawOutputValue(arr, "", 0)
		if !changed {
			return bytes.Clone(trimmed)
		}
		b, err := json.Marshal(sanitized)
		if err != nil {
			return nil
		}
		return b
	}
	var m map[string]any
	if json.Unmarshal(trimmed, &m) != nil {
		if len(trimmed) > maxInlineToolOutputBytes {
			return nil
		}
		return bytes.Clone(trimmed)
	}
	changed := false
	for _, k := range []string{"combinedOutput", "output", "text", "stdout", "stderr"} {
		if sv, ok := m[k].(string); ok && isRedundantOutputText(sv, effectiveOutput) {
			delete(m, k)
			changed = true
		}
	}
	if diffPatch != "" {
		for _, k := range []string{"diff_patch", "diff", "patch"} {
			if sv, ok := m[k].(string); ok && sv == diffPatch {
				delete(m, k)
				changed = true
			}
		}
	}
	if contentVal, ok := m["content"]; ok {
		switch cv := contentVal.(type) {
		case string:
			if isRedundantOutputText(cv, effectiveOutput) {
				delete(m, "content")
				changed = true
			}
		case []any:
			kept := make([]any, 0, len(cv))
			dropped := false
			for _, elem := range cv {
				if blk, isMap := elem.(map[string]any); isMap {
					if bt, pure := isPureTextBlockMap(blk); pure && isRedundantOutputText(bt, effectiveOutput) {
						dropped = true
						continue
					}
				}
				kept = append(kept, elem)
			}
			if dropped {
				changed = true
				if len(kept) == 0 {
					delete(m, "content")
				} else {
					m["content"] = kept
				}
			}
		}
	}
	if len(m) == 0 {
		return nil
	}
	if _, sanChanged := sanitizeRawOutputValue(m, "", 0); sanChanged {
		changed = true
	}
	if !changed {
		return bytes.Clone(trimmed)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

type encodedToolPayload struct {
	payloadJSON     string
	outputBlob      []byte
	previewOutput   string
	rawInput        json.RawMessage
	rawOutput       json.RawMessage
	diffPatch       string
	outputTruncated bool
}

func compactRawToolInput(raw json.RawMessage) json.RawMessage {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if len(trimmed) <= maxInlineToolInputBytes {
		return raw
	}
	var obj any
	if json.Unmarshal(trimmed, &obj) != nil {
		b, err := json.Marshal(truncateToolOutputHeadTail(string(trimmed), toolInputPreviewHeadBytes, toolInputPreviewTailBytes))
		if err != nil {
			return nil
		}
		return b
	}
	sanitized, changed := sanitizeToolJSONValue(obj, "", 0, maxInlineToolInputBytes, toolInputPreviewHeadBytes, toolInputPreviewTailBytes)
	if !changed {
		return raw
	}
	b, err := json.Marshal(sanitized)
	if err != nil {
		return nil
	}
	return b
}

func compactToolDiffPatch(diff string) string {
	if len(diff) <= maxInlineToolDiffBytes {
		return diff
	}
	return truncateToolOutputHeadTail(diff, toolPreviewHeadBytes, toolPreviewTailBytes)
}

func encodeToolPayloadForWire(in toolPayloadInput) encodedToolPayload {
	return encodeToolPayloadCommon(in, false)
}

func encodeToolPayloadForStorage(in toolPayloadInput) encodedToolPayload {
	return encodeToolPayloadCommon(in, true)
}

func encodeToolPayloadCommon(in toolPayloadInput, compressBlob bool) encodedToolPayload {
	effectiveOutput := in.output
	if strings.TrimSpace(effectiveOutput) == "" {
		effectiveOutput = extractRawOutputText(in.rawOutput)
	}
	var outputBlob []byte
	previewOutput := effectiveOutput
	outputTruncated := false
	if len(effectiveOutput) > maxInlineToolOutputBytes {
		outputTruncated = true
		if compressBlob {
			outputBlob = chatjournal.CompressOutputBlob(effectiveOutput)
		}
		previewOutput = truncateToolOutputHeadTail(effectiveOutput, toolPreviewHeadBytes, toolPreviewTailBytes)
	}
	compactedInput := compactRawToolInput(in.rawInput)
	compactedDiff := compactToolDiffPatch(in.diffPatch)
	compactedRaw := compactRawToolOutput(in.rawOutput, effectiveOutput, in.diffPatch)
	name := strings.TrimSpace(in.toolName)
	var body string
	if previewOutput == "" {
		body = name
	} else if len(previewOutput) <= maxToolTextDuplicateBytes {
		body = name
		if body != "" {
			body += "\n" + previewOutput
		} else {
			body = previewOutput
		}
	}
	payload := struct {
		Text            string          `json:"text,omitempty"`
		ToolName        string          `json:"tool_name,omitempty"`
		RawInput        json.RawMessage `json:"raw_input,omitempty"`
		RawOutput       json.RawMessage `json:"raw_output,omitempty"`
		Output          string          `json:"output,omitempty"`
		OutputTruncated bool            `json:"output_truncated,omitempty"`
		FilePath        string          `json:"file_path,omitempty"`
		DiffPatch       string          `json:"diff_patch,omitempty"`
		Added           int             `json:"added,omitempty"`
		Removed         int             `json:"removed,omitempty"`
		ExitCode        *int            `json:"exit_code,omitempty"`
		IsError         bool            `json:"is_error,omitempty"`
		Status          string          `json:"status,omitempty"`
		Lifecycle       string          `json:"lifecycle_state,omitempty"`
		DurationMs      int64           `json:"duration_ms,omitempty"`
		ExtRecordID     string          `json:"ext_record_id,omitempty"`
	}{
		Text:            body,
		ToolName:        name,
		RawInput:        compactedInput,
		RawOutput:       compactedRaw,
		Output:          previewOutput,
		OutputTruncated: outputTruncated,
		FilePath:        in.filePath,
		DiffPatch:       compactedDiff,
		Added:           in.added,
		Removed:         in.removed,
		ExitCode:        in.exitCode,
		IsError:         in.isError,
		Status:          in.lifecycle,
		Lifecycle:       in.lifecycle,
		DurationMs:      in.durationMs,
		ExtRecordID:     in.extRecordID,
	}
	b, _ := json.Marshal(payload)
	return encodedToolPayload{
		payloadJSON:     string(b),
		outputBlob:      outputBlob,
		previewOutput:   previewOutput,
		rawInput:        compactedInput,
		rawOutput:       compactedRaw,
		diffPatch:       compactedDiff,
		outputTruncated: outputTruncated,
	}
}

type toolWireMeta struct {
	itemID            string
	turnID            string
	producerAgentID   string
	producerParentRef string
	toolName          string
	filePath          string
	added             int
	removed           int
	exitCode          *int
	isError           bool
	lifecycle         string
	durationMs        int64
	startedAt         time.Time
	completedAt       time.Time
}

func buildToolWireItem(meta toolWireMeta, enc encodedToolPayload, cloneRawInput bool) chatjournal.WireItem {
	rawIn := enc.rawInput
	if cloneRawInput {
		rawIn = bytes.Clone(rawIn)
	}
	return chatjournal.WireItem{
		ItemID:            meta.itemID,
		Kind:              chatjournal.ItemKindToolCall,
		Role:              "tool",
		ProducerAgentID:   meta.producerAgentID,
		ProducerParentRef: meta.producerParentRef,
		TurnItemID:        meta.turnID,
		LifecycleState:    meta.lifecycle,
		OutputTruncated:   enc.outputTruncated,
		Text:              meta.toolName,
		OutputHead:        enc.previewOutput,
		ToolName:          meta.toolName,
		RawInput:          rawIn,
		RawOutput:         enc.rawOutput,
		FilePath:          meta.filePath,
		DiffPatch:         enc.diffPatch,
		Added:             meta.added,
		Removed:           meta.removed,
		ExitCode:          meta.exitCode,
		IsError:           meta.isError,
		DurationMs:        meta.durationMs,
		CreatedAt:         chatjournal.FormatTime(meta.startedAt),
		UpdatedAt:         chatjournal.FormatTime(meta.completedAt),
	}
}

func (s *Service) clearActiveTurnState(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ? WHERE session_id = ?`,
		chatjournal.FormatTime(time.Now().UTC()), sessionID,
	)
	return err
}

func (s *Service) clearActiveTurnStateAndFlushUsage(ctx context.Context, sessionID, turnID, usageJSON string) error {
	nowRaw := chatjournal.FormatTime(time.Now().UTC())
	if usageJSON == "" {
		_, err := s.db.ExecContext(
			ctx,
			`UPDATE chat_state SET active_turn_item_id = '', last_activity_at = ?
			 WHERE session_id = ? AND (active_turn_item_id = ? OR active_turn_item_id = '')`,
			nowRaw, sessionID, turnID,
		)
		return err
	}
	_, err := s.db.ExecContext(
		ctx,
		`UPDATE chat_state
		 SET active_turn_item_id = CASE WHEN active_turn_item_id = ? THEN '' ELSE active_turn_item_id END,
		     context_usage_json = ?,
		     last_activity_at = ?
		 WHERE session_id = ?
		   AND EXISTS (
			SELECT 1 FROM chat_sessions s
			WHERE s.id = chat_state.session_id AND s.closed_at IS NULL AND s.claim_status != 'closed'
		   )`,
		turnID, usageJSON, nowRaw, sessionID,
	)
	return err
}

type turnReverter interface {
	Revert(ctx context.Context, turnID string) error
}

func liveCapability[T any](
	live adapters.LiveSession,
	supports func(agenthost.SessionCapabilities) bool,
) (T, bool) {
	var zero T
	if rs, ok := live.(*agenthost.RemoteSession); ok && !supports(rs.Capabilities()) {
		return zero, false
	}
	v, ok := live.(T)
	return v, ok
}

func (s *Service) revertProvider(
	ctx context.Context,
	rec checkpoints.RewindRecord,
) (checkpoints.RewindProviderOutcome, error) {
	if s.opts.RevertProvider != nil {
		return s.opts.RevertProvider(ctx, rec)
	}
	live, _ := s.currentLiveSession(rec.SessionID)
	if live != nil {
		if rev, ok := liveCapability[turnReverter](
			live, func(c agenthost.SessionCapabilities) bool { return c.Reverter },
		); ok {
			s.cancelLiveDispatches(rec.SessionID, false)
			var turnID string
			_ = s.db.QueryRowContext(ctx, `
				SELECT turn_item_id FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`,
				rec.SessionID, rec.ExpectedEpoch, rec.ItemID,
			).Scan(&turnID)
			if strings.TrimSpace(turnID) == "" {
				turnID = rec.ItemID
			}
			if err := rev.Revert(ctx, turnID); err != nil {
				if !errors.Is(err, agenthost.ErrUnsupportedCapability) {
					return checkpoints.RewindProviderOutcome{OK: false, OutcomeUnknown: true}, err
				}
			} else {
				return checkpoints.RewindProviderOutcome{OK: true}, nil
			}
		}
	}
	if detached := s.detachLiveSession(rec.SessionID, false); detached != nil {
		_ = detached.Close(ctx)
	}
	sess, err := s.journal.GetSession(ctx, rec.SessionID)
	if err != nil {
		return checkpoints.RewindProviderOutcome{OK: false}, err
	}
	var targetOrdinal int64
	_ = s.db.QueryRowContext(ctx, `
		SELECT ordinal FROM chat_items WHERE session_id = ? AND epoch = ? AND item_id = ?`,
		rec.SessionID, rec.ExpectedEpoch, rec.ItemID,
	).Scan(&targetOrdinal)
	var contextBoundary int64
	_ = s.db.QueryRowContext(ctx, `
		SELECT context_boundary FROM chat_state WHERE session_id = ?`,
		rec.SessionID,
	).Scan(&contextBoundary)
	var retainedCount int
	_ = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM chat_items
		WHERE session_id = ? AND epoch = ? AND ordinal < ? AND sequence > ? AND kind != 'turn'`,
		rec.SessionID, rec.ExpectedEpoch, targetOrdinal, contextBoundary,
	).Scan(&retainedCount)
	var handoffJSON string
	if retainedCount > 0 {
		var maxSubRowID int64
		_ = s.db.QueryRowContext(ctx, `
			SELECT COALESCE(MAX(rowid), 0) FROM chat_submissions WHERE session_id = ?`,
			rec.SessionID,
		).Scan(&maxSubRowID)
		handoffJSON, err = handoff.EncodeContextCarryoverHandoff(sess.ProviderKind, sess.RuntimeFence, maxSubRowID)
		if err != nil {
			return checkpoints.RewindProviderOutcome{OK: false}, err
		}
	}
	now := chatjournal.FormatTime(time.Now().UTC())
	if _, err := s.db.ExecContext(ctx, `
		UPDATE chat_sessions
		SET provider_session_id = '', provider_handoff_json = ?, claim_status = 'idle', owner_pid = 0, updated_at = ?
		WHERE id = ?`, handoffJSON, now, rec.SessionID,
	); err != nil {
		return checkpoints.RewindProviderOutcome{OK: false}, err
	}
	return checkpoints.RewindProviderOutcome{OK: true}, nil
}

func (s *Service) detachLiveSession(sessionID string, markClosed bool) adapters.LiveSession {
	s.liveMu.Lock()
	if markClosed {
		s.closedSessions[sessionID] = struct{}{}
		delete(s.sessionPlans, sessionID)
		delete(s.ownerFences, sessionID)
		delete(s.turn1Ineligible, sessionID)
	}
	s.dispatchGen[sessionID]++
	delete(s.activeDispatches, sessionID)
	if life, ok := s.liveSessionLife[sessionID]; ok {
		delete(s.liveSessionLife, sessionID)
		if life.cancel != nil {
			life.cancel()
		}
	}
	entry := s.liveSessions[sessionID]
	delete(s.liveSessions, sessionID)
	delete(s.liveTurns, sessionID)
	delete(s.sessionCommands, sessionID)
	s.liveMu.Unlock()
	if entry != nil {
		return entry.session
	}
	return nil
}

func (s *Service) closeAllLiveSessions() {
	if s.liveCancel != nil {
		s.liveCancel()
	}
	s.liveMu.Lock()
	for _, life := range s.liveSessionLife {
		if life.cancel != nil {
			life.cancel()
		}
	}
	clear(s.liveSessionLife)
	sessions := make([]adapters.LiveSession, 0, len(s.liveSessions))
	closedIDs := make([]string, 0, len(s.liveSessions))
	for id, entry := range s.liveSessions {
		closedIDs = append(closedIDs, id)
		if entry != nil && entry.session != nil {
			sessions = append(sessions, entry.session)
		}
	}
	clear(s.liveSessions)
	clear(s.liveTurns)
	clear(s.sessionPlans)
	clear(s.turn1Ineligible)
	s.liveMu.Unlock()

	for _, live := range sessions {
		_ = live.Close(context.Background())
	}
	s.liveWG.Wait()
	s.releaseAllOwnedSessions()
	s.liveMu.Lock()
	clear(s.liveOpenLocks)
	s.liveMu.Unlock()
	if s.opts.OnSessionClosed != nil {
		for _, id := range closedIDs {
			s.opts.OnSessionClosed(id)
		}
	}
}

type agentHandoffSegment struct {
	ItemID            string `json:"item_id"`
	ProviderItemID    string `json:"provider_item_id,omitempty"`
	ProducerAgentID   string `json:"producer_agent_id,omitempty"`
	ProducerParentRef string `json:"producer_parent_ref,omitempty"`
	Role              string `json:"role"`
	Text              string `json:"text"`
	Lifecycle         string `json:"lifecycle,omitempty"`
	StartedAt         string `json:"started_at,omitempty"`
}

type agentHandoffTool struct {
	ItemID            string          `json:"item_id"`
	ProducerAgentID   string          `json:"producer_agent_id,omitempty"`
	ProducerParentRef string          `json:"producer_parent_ref,omitempty"`
	ToolName          string          `json:"tool_name,omitempty"`
	RawInput          json.RawMessage `json:"raw_input,omitempty"`
	RawOutput         json.RawMessage `json:"raw_output,omitempty"`
	FilePath          string          `json:"file_path,omitempty"`
	DiffPatch         string          `json:"diff_patch,omitempty"`
	HasDiff           bool            `json:"has_diff,omitempty"`
	Added             int             `json:"added,omitempty"`
	Removed           int             `json:"removed,omitempty"`
	ExitCode          *int            `json:"exit_code,omitempty"`
	IsError           bool            `json:"is_error,omitempty"`
	Output            string          `json:"output,omitempty"`
	OutputReplaced    bool            `json:"output_replaced,omitempty"`
	Lifecycle         string          `json:"lifecycle,omitempty"`
	StartedAt         string          `json:"started_at,omitempty"`
	CompletedAt       string          `json:"completed_at,omitempty"`
}

type agentHandoffSession struct {
	SessionID           string                `json:"session_id"`
	Epoch               string                `json:"epoch"`
	TurnID              string                `json:"turn_id,omitempty"`
	UserMessageID       string                `json:"user_message_id,omitempty"`
	TurnStartedAt       string                `json:"turn_started_at,omitempty"`
	TurnRunning         bool                  `json:"turn_running,omitempty"`
	TurnStartedEmitted  bool                  `json:"turn_started_emitted,omitempty"`
	Compacting          bool                  `json:"compacting,omitempty"`
	CompactingStartedAt string                `json:"compacting_started_at,omitempty"`
	ActiveSegments      []agentHandoffSegment `json:"active_segments,omitempty"`
	ActiveTools         []agentHandoffTool    `json:"active_tools,omitempty"`
	ActiveOrder         []string              `json:"active_order,omitempty"`
	ProviderKind        string                `json:"provider_kind"`
	WSLDistro           string                `json:"wsl_distro,omitempty"`
	Permission          string                `json:"permission,omitempty"`
	Model               string                `json:"model,omitempty"`
	Effort              string                `json:"effort,omitempty"`
	AfterSeq            uint64                `json:"after_seq"`
	Ref                 agenthost.HostRef     `json:"ref"`
}

type agentHandoffManifest struct {
	Version  int                   `json:"version"`
	SavedAt  string                `json:"saved_at"`
	Sessions []agentHandoffSession `json:"sessions"`
}

func (s *Service) agentHandoffManifestPath() string {
	if s == nil {
		return ""
	}
	dir := strings.TrimSpace(s.opts.HandoffDataDir)
	if dir == "" && s.opts.AgentHost != nil {
		dir = strings.TrimSpace(s.opts.AgentHost.DataDir())
	}
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "run", "agent-handoff.json")
}

// HasHostedSessions reports whether any live chat session is currently hosted in neowarp-agent.
func (s *Service) HasHostedSessions() bool {
	if s == nil {
		return false
	}
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	for _, entry := range s.liveSessions {
		if entry != nil && entry.remote != nil {
			return true
		}
	}
	return false
}

// AllActiveSessionsHosted reports whether every active chat session is backed by neowarp-agent.
func (s *Service) AllActiveSessionsHosted() bool {
	if s == nil {
		return false
	}
	activeSessions, _, _ := s.activeWorkSnapshot()
	s.liveMu.Lock()
	defer s.liveMu.Unlock()
	for sid := range activeSessions {
		entry := s.liveSessions[sid]
		if entry == nil || entry.remote == nil {
			return false
		}
	}
	for _, entry := range s.liveSessions {
		if entry != nil && entry.session != nil && entry.remote == nil {
			return false
		}
	}
	return true
}

func (s *Service) hasHostedLiveSession(sessionID string) bool {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return false
	}
	s.liveMu.Lock()
	entry := s.liveSessions[sessionID]
	ok := entry != nil && entry.remote != nil
	s.liveMu.Unlock()
	return ok
}

func (s *Service) isEntryMCPDirty(entry *liveSessionEntry) bool {
	if s == nil || entry == nil {
		return false
	}
	s.liveMu.Lock()
	dirty := entry.mcpDirty
	s.liveMu.Unlock()
	return dirty
}

// MarkBotSessionsMCPDirty flags matching live bot sessions so they roll over once idle
// and pick up newly added, updated, or removed MCP servers.
func (s *Service) MarkBotSessionsMCPDirty(botID string) {
	if s == nil {
		return
	}
	prefix := "bot-"
	if clean := strings.TrimSpace(botID); clean != "" {
		prefix = "bot-" + clean + "-"
	}
	var targets []string
	s.liveMu.Lock()
	for sid, entry := range s.liveSessions {
		if entry == nil || !strings.HasPrefix(sid, prefix) {
			continue
		}
		entry.mcpDirty = true
		targets = append(targets, sid)
	}
	s.liveMu.Unlock()
	for _, sid := range targets {
		s.maybeRolloverStaleHostedSession(sid)
	}
}

func (s *Service) isHostedEntryStale(entry *liveSessionEntry) bool {
	if s == nil || s.opts.AgentHost == nil || entry == nil {
		return false
	}
	s.liveMu.Lock()
	remote := entry.remote
	markedStale := entry.staleAgentHost
	s.liveMu.Unlock()
	if markedStale {
		return true
	}
	if remote == nil {
		return false
	}
	return s.opts.AgentHost.IsHostHashStale(remote.HostRef().BinaryHash)
}

func (s *Service) isLiveTurnOrCompacting(sessionID string) bool {
	s.liveMu.Lock()
	turn := s.liveTurns[sessionID]
	s.liveMu.Unlock()
	if turn == nil {
		return false
	}
	turn.mu.Lock()
	busy := (turn.active && !turn.finished) || turn.compacting
	turn.mu.Unlock()
	return busy
}

func (s *Service) maybeRolloverStaleHostedSession(sessionID string) {
	sid := strings.TrimSpace(sessionID)
	if s == nil || sid == "" || s.pendingPromptCount(sid) > 0 {
		return
	}
	s.liveMu.Lock()
	entry := s.liveSessions[sid]
	var sess adapters.LiveSession
	var remote *agenthost.RemoteSession
	var markedStale bool
	var mcpDirty bool
	var resetStale bool
	if entry != nil {
		sess = entry.session
		remote = entry.remote
		markedStale = entry.staleAgentHost
		mcpDirty = entry.mcpDirty
		resetStale = entry.resetGen != s.liveResetGen[sid]
	}
	s.liveMu.Unlock()
	if entry == nil || sess == nil {
		return
	}
	staleHost := remote != nil && s.opts.AgentHost != nil &&
		(markedStale || s.opts.AgentHost.IsHostHashStale(remote.HostRef().BinaryHash))
	if !staleHost && !mcpDirty && !resetStale {
		return
	}
	if s.isLiveTurnOrCompacting(sid) || s.hasActiveDispatch(sid) || s.pendingPromptCount(sid) > 0 {
		return
	}
	toClose := s.detachIdleLiveSession(sid, entry)
	if toClose == nil {
		return
	}
	go func(c adapters.LiveSession) {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = c.Close(closeCtx)
	}(toClose)
}

// DetachHostedSessionsForHotSwap detaches all neowarp-agent hosted sessions without terminating them,
// flushes stream buffers, and writes <dataDir>/run/agent-handoff.json for the successor daemon.
func (s *Service) DetachHostedSessionsForHotSwap(ctx context.Context) (int, error) {
	if s == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	s.detachingForHotSwap.Store(true)

	type detachItem struct {
		sid   string
		entry *liveSessionEntry
		turn  *liveTurnState
	}
	s.liveMu.Lock()
	items := make([]detachItem, 0, len(s.liveSessions))
	for sid, entry := range s.liveSessions {
		if entry == nil || entry.remote == nil {
			continue
		}
		items = append(items, detachItem{
			sid:   sid,
			entry: entry,
			turn:  s.liveTurns[sid],
		})
	}
	s.liveMu.Unlock()

	if len(items) == 0 {
		return 0, nil
	}
	slices.SortFunc(items, func(a, b detachItem) int {
		return strings.Compare(a.sid, b.sid)
	})

	manifest := agentHandoffManifest{
		Version:  1,
		SavedAt:  time.Now().UTC().Format(time.RFC3339Nano),
		Sessions: make([]agentHandoffSession, 0, len(items)),
	}
	var errs []error
	for _, it := range items {
		if derr := it.entry.remote.Detach(); derr != nil && !errors.Is(derr, agenthost.ErrSessionDetached) {
			errs = append(errs, derr)
		}
		s.FlushStream(it.sid)

		rec := agentHandoffSession{
			SessionID:    it.sid,
			ProviderKind: it.entry.providerKind,
			WSLDistro:    it.entry.wslDistro,
			Permission:   string(it.entry.perm),
			Model:        it.entry.model,
			Effort:       it.entry.effort,
			AfterSeq:     it.entry.remote.LastSeq(),
			Ref:          it.entry.remote.HostRef(),
		}
		if it.turn != nil {
			it.turn.mu.Lock()
			rec.Epoch = it.turn.epoch
			rec.TurnID = it.turn.turnID
			rec.UserMessageID = it.turn.userMessageID
			if !it.turn.startedAt.IsZero() {
				rec.TurnStartedAt = chatjournal.FormatTime(it.turn.startedAt)
			}
			rec.TurnRunning = it.turn.active && !it.turn.finished
			rec.TurnStartedEmitted = it.turn.turnStartedEmitted
			rec.Compacting = it.turn.compacting
			if it.turn.compacting && !it.turn.compactingStartedAt.IsZero() {
				rec.CompactingStartedAt = chatjournal.FormatTime(it.turn.compactingStartedAt)
			}
			if rec.TurnRunning {
				snapshotActiveTurnItemsForHandoff(it.turn, &rec)
			}
			it.turn.mu.Unlock()
		}
		if rec.Epoch == "" {
			if st, serr := s.loadSessionStateEpoch(ctx, it.sid); serr == nil {
				rec.Epoch = st
			}
		}
		manifest.Sessions = append(manifest.Sessions, rec)
	}

	s.liveMu.Lock()
	for _, it := range items {
		if s.liveSessions[it.sid] == it.entry {
			delete(s.liveSessions, it.sid)
		}
		if s.liveTurns[it.sid] == it.turn {
			delete(s.liveTurns, it.sid)
		}
		if life, ok := s.liveSessionLife[it.sid]; ok {
			if life.cancel != nil {
				life.cancel()
			}
			delete(s.liveSessionLife, it.sid)
		}
	}
	s.liveMu.Unlock()

	if s.liveCancel != nil {
		s.liveCancel()
	}
	s.liveWG.Wait()
	s.releaseAllOwnedSessions()

	if path := s.agentHandoffManifestPath(); path != "" {
		if err := writeAgentHandoffManifest(path, manifest); err != nil {
			errs = append(errs, err)
		}
	}
	return len(manifest.Sessions), errors.Join(errs...)
}

func (s *Service) loadSessionStateEpoch(ctx context.Context, sessionID string) (string, error) {
	rdb := s.readDB()
	if s == nil || rdb == nil {
		return "", nil
	}
	var epoch string
	err := rdb.QueryRowContext(
		ctx,
		`SELECT epoch FROM chat_state WHERE session_id = ?`,
		sessionID,
	).Scan(&epoch)
	return strings.TrimSpace(epoch), err
}

func writeAgentHandoffManifest(path string, manifest agentHandoffManifest) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(path, raw, 0o600)
	}
	return nil
}

// ReattachHostedSessionsOnStartup reattaches detached running turns and warm idle sessions
// from <dataDir>/run/agent-handoff.json and live neowarp-agent HostLeases without spawning new hosts.
func (s *Service) ReattachHostedSessionsOnStartup(ctx context.Context) (int, error) {
	if s == nil || s.opts.AgentHost == nil || s.db == nil {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	manifestPath := s.agentHandoffManifestPath()
	var manifest agentHandoffManifest
	hasManifest := false
	if manifestPath != "" {
		if raw, err := os.ReadFile(manifestPath); err == nil {
			if json.Unmarshal(raw, &manifest) == nil && len(manifest.Sessions) > 0 {
				hasManifest = true
			}
			_ = os.Remove(manifestPath)
		}
	}

	hasLiveLeases := false
	if dataDir := strings.TrimSpace(s.opts.AgentHost.DataDir()); dataDir != "" {
		hasLiveLeases = len(ipc.ListLiveHostLeases(dataDir, "agent")) > 0
	}
	if !hasManifest && !hasLiveLeases {
		return 0, nil
	}

	liveEntries, _ := s.opts.AgentHost.ListAllLiveSessions(ctx)
	liveByHostedID := make(map[string]agenthost.LiveSessionEntry, len(liveEntries))
	liveByKey := make(map[string]agenthost.LiveSessionEntry, len(liveEntries))
	for _, item := range liveEntries {
		if hid := strings.TrimSpace(item.Ref.HostedID); hid != "" {
			liveByHostedID[hid] = item
		}
		if key := strings.TrimSpace(item.Summary.SessionKey); key != "" {
			if _, exists := liveByKey[key]; !exists {
				liveByKey[key] = item
			}
		}
	}

	seen := make(map[string]struct{}, len(manifest.Sessions))
	candidates := make([]agentHandoffSession, 0, len(manifest.Sessions))
	for _, rec := range manifest.Sessions {
		sid := strings.TrimSpace(rec.SessionID)
		if sid == "" {
			continue
		}
		if _, dup := seen[sid]; dup {
			continue
		}
		seen[sid] = struct{}{}
		candidates = append(candidates, rec)
	}

	for _, item := range liveEntries {
		sid := strings.TrimSpace(item.Summary.SessionKey)
		if sid == "" {
			continue
		}
		if _, dup := seen[sid]; dup {
			continue
		}
		seen[sid] = struct{}{}
		candidates = append(candidates, agentHandoffSession{
			SessionID:    sid,
			ProviderKind: CanonicalProvider(item.Summary.Provider),
			TurnRunning:  item.Summary.Busy,
			AfterSeq:     item.Summary.LastSeq,
			Ref:          item.Ref,
		})
	}

	reattached := 0
	var errs []error
	for _, rec := range candidates {
		sid := strings.TrimSpace(rec.SessionID)
		liveItem, hasLive := liveByHostedID[strings.TrimSpace(rec.Ref.HostedID)]
		if !hasLive && sid != "" {
			liveItem, hasLive = liveByKey[sid]
		}
		hostHash := strings.TrimSpace(rec.Ref.BinaryHash)
		if hostHash == "" && hasLive {
			hostHash = strings.TrimSpace(liveItem.Ref.BinaryHash)
		}
		staleHost := s.opts.AgentHost.IsHostHashStale(hostHash)
		if staleHost {
			isBusy := rec.TurnRunning || rec.Compacting || s.pendingPromptCount(sid) > 0
			if hasLive && (liveItem.Summary.Busy || liveItem.Summary.PendingInbound > 0) {
				isBusy = true
			}
			if !isBusy {
				if hasLive {
					_ = s.opts.AgentHost.CloseHostedSession(ctx, liveItem.Ref)
					if strings.TrimSpace(rec.Ref.HostedID) != "" &&
						(strings.TrimSpace(rec.Ref.HostedID) != strings.TrimSpace(liveItem.Ref.HostedID) ||
							strings.TrimSpace(rec.Ref.Endpoint.Address) != strings.TrimSpace(liveItem.Ref.Endpoint.Address)) {
						_ = s.opts.AgentHost.CloseHostedSession(ctx, rec.Ref)
					}
					continue
				}
				if s.opts.AgentHost.CloseHostedSessionIfIdle(ctx, rec.Ref) {
					continue
				}
			}
		}
		if err := s.reattachOneHostedSession(ctx, rec, staleHost); err != nil {
			errs = append(errs, err)
			continue
		}
		reattached++
	}
	return reattached, errors.Join(errs...)
}

func (s *Service) reattachOneHostedSession(ctx context.Context, rec agentHandoffSession, staleHost bool) error {
	sid := strings.TrimSpace(rec.SessionID)
	if sid == "" || rec.Ref.HostedID == "" || rec.Ref.Endpoint.Address == "" {
		return nil
	}
	sess, err := s.journal.GetSession(ctx, sid)
	if err != nil || sess.ClosedAt != nil || sess.ClaimStatus == "closed" {
		return nil
	}
	epoch := strings.TrimSpace(rec.Epoch)
	if epoch == "" {
		if ep, eerr := s.loadSessionStateEpoch(ctx, sid); eerr == nil {
			epoch = ep
		}
	}
	provider := CanonicalProvider(rec.ProviderKind)
	if provider == "" {
		provider = CanonicalProvider(sess.ProviderKind)
	}
	wslDistro := strings.TrimSpace(rec.WSLDistro)
	if wslDistro == "" {
		wslDistro = resolveWSLDistro(sess.EnvID, "")
	}
	entry := &liveSessionEntry{
		staleAgentHost: staleHost,
		providerKind:   provider,
		wslDistro:      wslDistro,
		perm:           adapters.PermissionMode(strings.TrimSpace(rec.Permission)),
		model:          strings.TrimSpace(rec.Model),
		effort:         strings.TrimSpace(rec.Effort),
	}
	var turn *liveTurnState
	if rec.TurnRunning || rec.Compacting {
		turnID := strings.TrimSpace(rec.TurnID)
		if turnID == "" {
			turnID = newChatID("turn")
		}
		turnStartedAt := chatjournal.ParseTime(rec.TurnStartedAt)
		if turnStartedAt.IsZero() {
			turnStartedAt = time.Now().UTC()
		}
		compactingStartedAt := chatjournal.ParseTime(rec.CompactingStartedAt)
		if rec.Compacting && compactingStartedAt.IsZero() {
			compactingStartedAt = time.Now().UTC()
		}
		turn = &liveTurnState{
			entry:               entry,
			epoch:               epoch,
			turnID:              turnID,
			userMessageID:       strings.TrimSpace(rec.UserMessageID),
			startedAt:           turnStartedAt,
			turnStartedEmitted:  rec.TurnStartedEmitted,
			active:              rec.TurnRunning,
			compacting:          rec.Compacting,
			compactingStartedAt: compactingStartedAt,
			activeText:          make(map[string]*liveTextSegment, len(rec.ActiveSegments)),
			tools:               make(map[string]*liveToolState, len(rec.ActiveTools)),
		}
		s.restoreActiveTurnItemsFromHandoff(sid, epoch, turn, rec)
	}
	if _, ok := s.getOrCreateSessionLiveCtx(sid); !ok {
		return nil
	}
	s.liveMu.Lock()
	s.liveSessions[sid] = entry
	if turn != nil {
		turn.dispatchGen = s.dispatchGen[sid]
		turn.clearGen = s.clearGen[sid]
		s.liveTurns[sid] = turn
	}
	s.liveMu.Unlock()
	if turn != nil {
		s.claimSessionOwnership(ctx, sid, sess.ProviderSessionID)
	}

	projectKey := projectKeyForSession(sess)
	hooks := agenthost.SessionHooks{
		OnEvent: func(ev adapters.SessionEvent) {
			s.handleLiveAdapterEvent(sid, epoch, entry, ev)
		},
		OnInboundRequest: func(reqCtx context.Context, req adapters.InboundRequest) (adapters.InboundDecision, error) {
			return s.handleLiveInboundRequest(reqCtx, sid, epoch, provider, projectKey, entry, req)
		},
	}
	rs, attachRes, err := s.opts.AgentHost.AttachExisting(ctx, rec.Ref, rec.AfterSeq, hooks)
	if err != nil {
		s.liveMu.Lock()
		if s.liveSessions[sid] == entry {
			delete(s.liveSessions, sid)
		}
		if turn != nil && s.liveTurns[sid] == turn {
			delete(s.liveTurns, sid)
		}
		s.liveMu.Unlock()
		if turn != nil {
			var ids []string
			for _, ent := range turn.order {
				if ent.itemID != "" {
					ids = append(ids, ent.itemID)
				}
			}
			s.forgetStreamItems(sid, ids...)
		}
		return err
	}

	attachedStale := staleHost || s.opts.AgentHost.IsHostHashStale(attachRes.BinaryHash)
	s.liveMu.Lock()
	entry.session = rs
	entry.remote = rs
	entry.staleAgentHost = attachedStale
	if turn == nil && attachRes.Busy {
		bt := &liveTurnState{
			entry:       entry,
			epoch:       epoch,
			turnID:      newChatID("turn"),
			dispatchGen: s.dispatchGen[sid],
			clearGen:    s.clearGen[sid],
			startedAt:   time.Now().UTC(),
			active:      true,
			tools:       make(map[string]*liveToolState),
		}
		s.liveTurns[sid] = bt
		s.liveMu.Unlock()
		s.claimSessionOwnership(ctx, sid, sess.ProviderSessionID)
		return nil
	}
	s.liveMu.Unlock()
	if attachedStale {
		s.maybeRolloverStaleHostedSession(sid)
	}
	return nil
}

func snapshotActiveTurnItemsForHandoff(turn *liveTurnState, rec *agentHandoffSession) {
	seenSeg := make(map[string]struct{}, len(turn.activeText))
	seenTool := make(map[string]struct{}, len(turn.tools))
	appendSeg := func(seg *liveTextSegment) {
		if seg == nil || seg.persisted || seg.itemID == "" {
			return
		}
		if _, dup := seenSeg[seg.itemID]; dup {
			return
		}
		seenSeg[seg.itemID] = struct{}{}
		rec.ActiveOrder = append(rec.ActiveOrder, seg.itemID)
		rec.ActiveSegments = append(rec.ActiveSegments, agentHandoffSegment{
			ItemID:            seg.itemID,
			ProviderItemID:    seg.providerItemID,
			ProducerAgentID:   seg.producerAgentID,
			ProducerParentRef: seg.producerParentRef,
			Role:              seg.role,
			Text:              seg.buf.String(),
			Lifecycle:         seg.lifecycle,
			StartedAt:         chatjournal.FormatTime(seg.startedAt),
		})
	}
	appendTool := func(ts *liveToolState) {
		if ts == nil || ts.persisted || ts.itemID == "" {
			return
		}
		if _, dup := seenTool[ts.itemID]; dup {
			return
		}
		seenTool[ts.itemID] = struct{}{}
		var exitCode *int
		if ts.exitCode != nil {
			c := *ts.exitCode
			exitCode = &c
		}
		rec.ActiveOrder = append(rec.ActiveOrder, ts.itemID)
		rec.ActiveTools = append(rec.ActiveTools, agentHandoffTool{
			ItemID:            ts.itemID,
			ProducerAgentID:   ts.producerAgentID,
			ProducerParentRef: ts.producerParentRef,
			ToolName:          ts.toolName,
			RawInput:          bytes.Clone(ts.rawInput),
			RawOutput:         bytes.Clone(ts.rawOutput),
			FilePath:          ts.filePath,
			DiffPatch:         ts.diffPatch,
			HasDiff:           ts.hasDiff,
			Added:             ts.added,
			Removed:           ts.removed,
			ExitCode:          exitCode,
			IsError:           ts.isError,
			Output:            ts.output.String(),
			OutputReplaced:    ts.outputReplaced,
			Lifecycle:         ts.lifecycle,
			StartedAt:         chatjournal.FormatTime(ts.startedAt),
			CompletedAt:       chatjournal.FormatTime(ts.completedAt),
		})
	}
	for _, ent := range turn.order {
		if ent.segment != nil {
			appendSeg(ent.segment)
		} else if ent.tool != nil {
			appendTool(ent.tool)
		}
	}
	if len(turn.activeText) > 0 {
		keys := make([]string, 0, len(turn.activeText))
		for k := range turn.activeText {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			appendSeg(turn.activeText[k])
		}
	}
	if len(turn.tools) > 0 {
		keys := make([]string, 0, len(turn.tools))
		for k := range turn.tools {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			appendTool(turn.tools[k])
		}
	}
}

func (s *Service) restoreActiveTurnItemsFromHandoff(
	sid, epoch string,
	turn *liveTurnState,
	rec agentHandoffSession,
) {
	segByID := make(map[string]*liveTextSegment, len(rec.ActiveSegments))
	for _, seg := range rec.ActiveSegments {
		if seg.ItemID == "" {
			continue
		}
		startedAt := chatjournal.ParseTime(seg.StartedAt)
		if startedAt.IsZero() {
			startedAt = turn.startedAt
		}
		lc := strings.TrimSpace(seg.Lifecycle)
		if lc == "" {
			lc = "running"
		}
		ls := &liveTextSegment{
			itemID:            seg.ItemID,
			providerItemID:    seg.ProviderItemID,
			producerAgentID:   seg.ProducerAgentID,
			producerParentRef: seg.ProducerParentRef,
			role:              seg.Role,
			startedAt:         startedAt,
			lifecycle:         lc,
		}
		ls.buf.WriteString(seg.Text)
		turn.activeText[strings.TrimSpace(seg.ProducerAgentID)] = ls
		segByID[ls.itemID] = ls
		s.seedRestoredStreamItem(sid, epoch, ls.itemID, streamItemMeta{
			kind:              chatjournal.ItemKindMessage,
			role:              ls.role,
			producerAgentID:   ls.producerAgentID,
			producerParentRef: ls.producerParentRef,
			turnItemID:        turn.turnID,
			lifecycle:         ls.lifecycle,
			createdAt:         chatjournal.FormatTime(ls.startedAt),
		}, seg.Text)
	}
	toolByID := make(map[string]*liveToolState, len(rec.ActiveTools))
	for _, ht := range rec.ActiveTools {
		if ht.ItemID == "" {
			continue
		}
		startedAt := chatjournal.ParseTime(ht.StartedAt)
		if startedAt.IsZero() {
			startedAt = turn.startedAt
		}
		completedAt := chatjournal.ParseTime(ht.CompletedAt)
		lc := strings.TrimSpace(ht.Lifecycle)
		if lc == "" {
			lc = "running"
		}
		var exitCode *int
		if ht.ExitCode != nil {
			c := *ht.ExitCode
			exitCode = &c
		}
		ts := &liveToolState{
			itemID:            ht.ItemID,
			producerAgentID:   ht.ProducerAgentID,
			producerParentRef: ht.ProducerParentRef,
			toolName:          ht.ToolName,
			rawInput:          bytes.Clone(ht.RawInput),
			rawOutput:         bytes.Clone(ht.RawOutput),
			filePath:          ht.FilePath,
			diffPatch:         ht.DiffPatch,
			hasDiff:           ht.HasDiff,
			added:             ht.Added,
			removed:           ht.Removed,
			exitCode:          exitCode,
			isError:           ht.IsError,
			outputReplaced:    ht.OutputReplaced,
			lifecycle:         lc,
			startedAt:         startedAt,
			completedAt:       completedAt,
		}
		if ht.Output != "" {
			ts.output.WriteString(ht.Output)
		}
		turn.tools[ts.itemID] = ts
		toolByID[ts.itemID] = ts
		streamPayload := encodeToolPayloadForWire(toolPayloadInput{
			toolName:   ts.toolName,
			rawInput:   ts.rawInput,
			filePath:   ts.filePath,
			diffPatch:  ts.diffPatch,
			added:      ts.added,
			removed:    ts.removed,
			exitCode:   ts.exitCode,
			isError:    ts.isError,
			lifecycle:  ts.lifecycle,
			durationMs: durationMillis(ts.startedAt, ts.completedAt),
		}).payloadJSON
		s.seedRestoredStreamItem(sid, epoch, ts.itemID, streamItemMeta{
			kind:              chatjournal.ItemKindToolCall,
			role:              "tool",
			producerAgentID:   ts.producerAgentID,
			producerParentRef: ts.producerParentRef,
			turnItemID:        turn.turnID,
			toolName:          ts.toolName,
			rawInput:          ts.rawInput,
			filePath:          ts.filePath,
			diffPatch:         ts.diffPatch,
			added:             ts.added,
			removed:           ts.removed,
			exitCode:          ts.exitCode,
			isError:           ts.isError,
			lifecycle:         ts.lifecycle,
			payloadJSON:       streamPayload,
			createdAt:         chatjournal.FormatTime(ts.startedAt),
		}, ht.Output)
	}
	ordered := make(map[string]struct{}, len(segByID)+len(toolByID))
	addSegOrder := func(ls *liveTextSegment) {
		if ls == nil {
			return
		}
		if _, dup := ordered[ls.itemID]; dup {
			return
		}
		ordered[ls.itemID] = struct{}{}
		kind := liveItemAssistant
		if ls.role == "reasoning" {
			kind = liveItemReasoning
		}
		turn.order = append(turn.order, liveTurnOrderEntry{kind: kind, itemID: ls.itemID, segment: ls})
	}
	addToolOrder := func(ts *liveToolState) {
		if ts == nil {
			return
		}
		if _, dup := ordered[ts.itemID]; dup {
			return
		}
		ordered[ts.itemID] = struct{}{}
		turn.order = append(turn.order, liveTurnOrderEntry{kind: liveItemTool, itemID: ts.itemID, tool: ts})
	}
	for _, id := range rec.ActiveOrder {
		if ls, ok := segByID[id]; ok {
			addSegOrder(ls)
		} else if ts, ok := toolByID[id]; ok {
			addToolOrder(ts)
		}
	}
	for _, seg := range rec.ActiveSegments {
		addSegOrder(segByID[seg.ItemID])
	}
	for _, ht := range rec.ActiveTools {
		addToolOrder(toolByID[ht.ItemID])
	}
}

func liveSessionEndpointConfig(providerKind, accountHome string) (string, map[string]string) {
	if providerKind != "agui" {
		return "", nil
	}
	acct := strings.TrimSpace(accountHome)
	cmd := strings.TrimSpace(os.Getenv("NEOWARP_AGUI_URL"))
	if strings.HasPrefix(strings.ToLower(acct), "http://") ||
		strings.HasPrefix(strings.ToLower(acct), "https://") {
		cmd = acct
	}
	var env map[string]string
	if hdr := strings.TrimSpace(os.Getenv("AGUI_AUTH_HEADER")); hdr != "" {
		env = map[string]string{"AGUI_AUTH_HEADER": hdr}
	}
	if tok := strings.TrimSpace(os.Getenv("AGUI_AUTH_TOKEN")); tok != "" {
		if env == nil {
			env = make(map[string]string, 1)
		}
		env["AGUI_AUTH_TOKEN"] = tok
	}
	return cmd, env
}

func attachmentsToContentParts(atts []rpcv1.ChatAttachmentRef, wslDistro string) []adapters.ContentPart {
	if len(atts) == 0 {
		return nil
	}
	parts := make([]adapters.ContentPart, 0, len(atts))
	for _, att := range atts {
		p := strings.TrimSpace(att.Path)
		if p == "" {
			continue
		}
		mt := attachments.AttachmentMIMEType(att, nil)
		if strings.HasPrefix(mt, "image/") {
			var encoded string
			if raw, err := attachments.ReadBoundedRegularFile(p, attachments.MaxAttachmentBytes); err == nil {
				encoded = base64.StdEncoding.EncodeToString(raw)
			}
			parts = append(parts, adapters.ContentPart{
				Type:     "image",
				MIMEType: mt,
				Data:     encoded,
				FilePath: p,
			})
			continue
		}
		displayPath := wspath.ToWSLGuestPath(p, wslDistro)
		name := strings.TrimSpace(att.Name)
		if name == "" {
			if strings.TrimSpace(wslDistro) != "" && strings.HasPrefix(displayPath, "/") {
				name = path.Base(displayPath)
			} else {
				name = filepath.Base(p)
			}
		}
		parts = append(parts, adapters.ContentPart{
			Type:     "file",
			Text:     fmt.Sprintf("[attachment: %s] %s", name, displayPath),
			MIMEType: mt,
			FilePath: displayPath,
		})
	}
	if len(parts) == 0 {
		return nil
	}
	return parts
}
