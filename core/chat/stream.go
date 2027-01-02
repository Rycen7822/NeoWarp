package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	chatjournal "github.com/Rycen7822/NeoWarp/core/chat/journal"
)

type streamItemMeta struct {
	kind              chatjournal.ItemKind
	role              string
	producerAgentID   string
	producerParentRef string
	turnItemID        string
	toolName          string
	rawInput          json.RawMessage
	filePath          string
	diffPatch         string
	added             int
	removed           int
	exitCode          *int
	isError           bool
	lifecycle         string
	payloadJSON       string
	createdAt         string
	metaDirty         bool
	protected         bool
	metaSeq           uint64
}

type wireSubscriber struct {
	id      string
	encoder *chatjournal.TextAppendEncoder
	emit    func(chatjournal.WireEvent) bool
}

type sessionStream struct {
	emitMu          sync.Mutex
	mu              sync.Mutex
	sessionID       string
	epoch           string
	meta            map[string]streamItemMeta
	lastEmittedText map[string]string
	lastEmittedSeq  map[string]uint64
	metaSeq         uint64
	encoder         *chatjournal.TextAppendEncoder
	subscribers     map[string]*wireSubscriber
	coalescer       *chatjournal.DeltaCoalescer

	protectedMu sync.Mutex
	protected   map[string]struct{}
}

func newDefaultTextAppendEncoder() *chatjournal.TextAppendEncoder {
	return chatjournal.NewTextAppendEncoder(chatjournal.TextAppendCaps{
		TextAppend:       true,
		ToolOutputAppend: true,
	})
}

func (s *Service) lookupStream(sessionID string) *sessionStream {
	s.streamMu.RLock()
	st := s.streams[sessionID]
	s.streamMu.RUnlock()
	return st
}

func (s *Service) getOrCreateStream(sessionID, epoch string) *sessionStream {
	return s.getOrCreateStreamChecked(sessionID, epoch, false, false, 0)
}

func setStreamEpoch(st *sessionStream, epoch string) {
	if epoch == "" {
		return
	}
	st.mu.Lock()
	st.epoch = epoch
	st.mu.Unlock()
}

func (s *Service) getOrCreateStreamChecked(
	sessionID, epoch string, checkOpen, checkClearGen bool, expectedClearGen uint64,
) *sessionStream {
	if !checkOpen && !checkClearGen {
		if st := s.lookupStream(sessionID); st != nil {
			setStreamEpoch(st, epoch)
			return st
		}
	}
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if checkOpen && s.isSessionClosed(sessionID) {
		return nil
	}
	if checkClearGen && s.sessionClearGen(sessionID) != expectedClearGen {
		return nil
	}
	if st, ok := s.streams[sessionID]; ok {
		setStreamEpoch(st, epoch)
		return st
	}
	st := &sessionStream{
		sessionID:       sessionID,
		epoch:           epoch,
		meta:            make(map[string]streamItemMeta),
		lastEmittedText: make(map[string]string),
		lastEmittedSeq:  make(map[string]uint64),
		encoder:         newDefaultTextAppendEncoder(),
		subscribers:     make(map[string]*wireSubscriber),
		protected:       make(map[string]struct{}),
	}
	st.coalescer = chatjournal.NewDeltaCoalescer(chatjournal.DeltaCoalescerOptions{
		Window: chatjournal.DefaultCoalesceWindow,
		ProtectedPredicate: func(key string) bool {
			st.protectedMu.Lock()
			_, ok := st.protected[key]
			st.protectedMu.Unlock()
			return ok
		},
		Emit: func(itemID string, snap chatjournal.DeltaSnapshot) bool {
			return s.emitCoalescedDelta(st, itemID, snap)
		},
		AfterEvict: func(itemID string) {
			pruneEvictedStreamMeta(st, itemID)
		},
	})
	s.streams[sessionID] = st
	return st
}

func (s *Service) emitCoalescedDelta(st *sessionStream, itemID string, snap chatjournal.DeltaSnapshot) bool {
	st.emitMu.Lock()
	defer st.emitMu.Unlock()
	st.mu.Lock()
	meta, ok := st.meta[itemID]
	curEpoch := st.epoch
	if !ok || meta.kind == "" {
		st.mu.Unlock()
		return true
	}
	st.lastEmittedSeq[itemID] = meta.metaSeq
	if meta.kind != chatjournal.ItemKindToolCall && strings.TrimSpace(snap.Text) == "" {
		st.mu.Unlock()
		return true
	}
	if prev, emittedBefore := st.lastEmittedText[itemID]; emittedBefore && prev == snap.Text && !meta.metaDirty {
		st.mu.Unlock()
		return true
	}
	st.lastEmittedText[itemID] = snap.Text
	if meta.metaDirty {
		meta.metaDirty = false
		st.meta[itemID] = meta
	}
	st.mu.Unlock()

	wire := chatjournal.WireItem{
		ItemID:            itemID,
		Kind:              meta.kind,
		Role:              meta.role,
		ProducerAgentID:   meta.producerAgentID,
		ProducerParentRef: meta.producerParentRef,
		TurnItemID:        meta.turnItemID,
		LifecycleState:    "running",
	}
	if wire.Kind == chatjournal.ItemKindToolCall {
		if meta.lifecycle != "" {
			wire.LifecycleState = meta.lifecycle
		}
		wire.Text = meta.toolName
		wire.OutputHead = snap.Text
		wire.ToolName = meta.toolName
		wire.RawInput = bytes.Clone(meta.rawInput)
		wire.FilePath = meta.filePath
		wire.DiffPatch = meta.diffPatch
		wire.Added = meta.added
		wire.Removed = meta.removed
		if meta.exitCode != nil {
			code := *meta.exitCode
			wire.ExitCode = &code
		}
		wire.IsError = meta.isError
		wire.PayloadJSON = meta.payloadJSON
		wire.CreatedAt = meta.createdAt
	} else {
		wire.Text = snap.Text
	}
	s.emitStreamEventLocked(st, chatjournal.WireEvent{
		Type:           chatjournal.WireEventBatch,
		Epoch:          curEpoch,
		Items:          []chatjournal.WireItem{wire},
		TurnRunning:    true,
		PendingPrompts: s.pendingPromptCount(st.sessionID),
	})
	return true
}

func pruneEvictedStreamMeta(st *sessionStream, itemID string) {
	st.mu.Lock()
	if meta, ok := st.meta[itemID]; ok && meta.metaSeq == st.lastEmittedSeq[itemID] {
		delete(st.meta, itemID)
		delete(st.lastEmittedText, itemID)
		delete(st.lastEmittedSeq, itemID)
	}
	st.mu.Unlock()
}

// SubscribeWire attaches a subscriber with an isolated TextAppendEncoder (re-subscribing
// resets only that subscriber's encoder; returning false from emit auto-prunes it).
func (s *Service) SubscribeWire(
	sessionID, subscriberID string,
	emit func(chatjournal.WireEvent) bool,
) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(subscriberID) == "" || emit == nil {
		return
	}
	st := s.getOrCreateStream(sessionID, "")
	st.emitMu.Lock()
	st.subscribers[subscriberID] = &wireSubscriber{
		id:      subscriberID,
		encoder: newDefaultTextAppendEncoder(),
		emit:    emit,
	}
	st.emitMu.Unlock()
	s.ensureExternalSyncPoller(sessionID)
}

func (s *Service) SubscribeWireWithSnapshot(
	sessionID, subscriberID string,
	emit func(chatjournal.WireEvent),
) (func(), *chatjournal.WireEvent) {
	cleanSess := strings.TrimSpace(sessionID)
	cleanSub := strings.TrimSpace(subscriberID)
	if s == nil || cleanSess == "" || cleanSub == "" || emit == nil {
		return func() {}, nil
	}
	var fallbackEpoch, fallbackUsageJSON string
	if s.journal != nil {
		if js, err := s.journal.GetState(context.Background(), cleanSess); err == nil {
			fallbackEpoch = js.Epoch
			fallbackUsageJSON = strings.TrimSpace(js.ContextUsageJSON)
		}
	}
	st := s.getOrCreateStream(cleanSess, fallbackEpoch)

	var snap *chatjournal.WireEvent
	for {
		turn := s.currentLiveTurn(cleanSess)
		if turn != nil {
			turn.mu.Lock()
		}
		st.emitMu.Lock()
		s.liveMu.Lock()
		curTurn := s.liveTurns[cleanSess]
		if curTurn != turn {
			s.liveMu.Unlock()
			st.emitMu.Unlock()
			if turn != nil {
				turn.mu.Unlock()
			}
			continue
		}
		planSteps := slices.Clone(s.sessionPlans[cleanSess])
		commands := slices.Clone(s.sessionCommands[cleanSess])
		s.liveMu.Unlock()

		sub := &wireSubscriber{
			id:      cleanSub,
			encoder: newDefaultTextAppendEncoder(),
			emit: func(ev chatjournal.WireEvent) bool {
				emit(ev)
				return true
			},
		}
		st.subscribers[cleanSub] = sub

		var hasSnap bool
		var encoded chatjournal.WireEvent
		pendingCount := s.pendingPromptCount(cleanSess)
		if turn != nil && ((turn.active && !turn.finished) || turn.compacting || pendingCount > 0) {
			rawSnap := buildLiveTurnSnapshotLocked(turn, fallbackEpoch, fallbackUsageJSON, planSteps, commands, pendingCount)
			encoded = sub.encoder.Encode(rawSnap)
			hasSnap = true
			snapCopy := encoded
			snap = &snapCopy
		} else if pendingCount > 0 {
			compacting := false
			rawSnap := chatjournal.WireEvent{
				Type:             chatjournal.WireEventSnapshot,
				Epoch:            fallbackEpoch,
				TurnRunning:      false,
				Compacting:       &compacting,
				PendingPrompts:   pendingCount,
				ContextUsageJSON: fallbackUsageJSON,
			}
			encoded = sub.encoder.Encode(rawSnap)
			hasSnap = true
			snapCopy := encoded
			snap = &snapCopy
		}
		if turn != nil {
			turn.mu.Unlock()
		}
		if hasSnap {
			emit(encoded)
		}
		st.emitMu.Unlock()
		break
	}
	s.ensureExternalSyncPoller(cleanSess)
	return func() {
		s.UnsubscribeWire(cleanSess, cleanSub)
	}, snap
}

func (s *Service) UnsubscribeWire(sessionID, subscriberID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(subscriberID) == "" {
		return
	}
	st := s.lookupStream(sessionID)
	if st == nil {
		return
	}
	st.emitMu.Lock()
	delete(st.subscribers, subscriberID)
	empty := len(st.subscribers) == 0
	st.emitMu.Unlock()
	if empty {
		s.stopExternalSyncPoller(sessionID)
	}
}

// PublishDelta appends streaming text for a chat item into the session's
// delta coalescer and emits textAppend/toolOutputAppend frames via EmitWireEvent.
func (s *Service) PublishDelta(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, delta string,
) error {
	return s.publishStreamText(ctx, sessionID, epoch, itemID, kind, role, turnItemID, delta, false, false)
}

// PublishReplace replaces buffered streaming text for a chat item (e.g. rolling-tail
// or progress-rewrite tool output) and schedules a coalesced wire emit.
func (s *Service) PublishReplace(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, text string,
) error {
	return s.publishStreamText(ctx, sessionID, epoch, itemID, kind, role, turnItemID, text, false, true)
}

func (s *Service) publishStreamText(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, text string,
	protect, replace bool,
) error {
	if ctx != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(itemID) == "" {
		return fmt.Errorf("%w: session_id and item_id are required", ErrInvalidArgument)
	}
	var err error
	if epoch, err = s.resolveEpoch(ctx, sessionID, epoch); err != nil {
		return err
	}
	if kind == "" {
		kind = chatjournal.ItemKindMessage
	}
	if kind == chatjournal.ItemKindMessage && role == "" {
		role = "assistant"
	}
	stream := s.getOrCreateStream(sessionID, "")
	needProtect := false
	stream.mu.Lock()
	stream.epoch = epoch
	prev := stream.meta[itemID]
	stream.metaSeq++
	prev.kind = kind
	prev.role = role
	prev.turnItemID = turnItemID
	prev.metaSeq = stream.metaSeq
	if protect && !prev.protected {
		prev.protected = true
		needProtect = true
	}
	stream.meta[itemID] = prev
	stream.mu.Unlock()
	if needProtect {
		stream.protectedMu.Lock()
		stream.protected[itemID] = struct{}{}
		stream.protectedMu.Unlock()
	}
	var ok bool
	if replace {
		ok = stream.coalescer.Replace(itemID, text)
	} else {
		ok = stream.coalescer.Append(itemID, text)
	}
	if !ok {
		return ErrStreamBackpressure
	}
	return nil
}

func (s *Service) protectStreamItem(sessionID, epoch, itemID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(itemID) == "" {
		return
	}
	st := s.getOrCreateStream(sessionID, epoch)
	st.protectedMu.Lock()
	st.protected[itemID] = struct{}{}
	st.protectedMu.Unlock()
}

func (s *Service) setStreamToolMeta(sessionID, epoch, itemID string, next streamItemMeta) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(itemID) == "" {
		return
	}
	stream := s.getOrCreateStream(sessionID, epoch)
	stream.mu.Lock()
	meta := stream.meta[itemID]
	if next.kind != "" {
		meta.kind = next.kind
	}
	if next.role != "" {
		meta.role = next.role
	}
	if next.producerAgentID != "" {
		meta.producerAgentID = next.producerAgentID
	}
	if next.producerParentRef != "" {
		meta.producerParentRef = next.producerParentRef
	}
	if next.turnItemID != "" {
		meta.turnItemID = next.turnItemID
	}
	if next.toolName != "" {
		meta.toolName = next.toolName
	}
	if len(next.rawInput) > 0 {
		meta.rawInput = bytes.Clone(next.rawInput)
	}
	if next.filePath != "" {
		meta.filePath = next.filePath
	}
	if next.diffPatch != "" {
		meta.diffPatch = next.diffPatch
	}
	if next.added > 0 {
		meta.added = next.added
	}
	if next.removed > 0 {
		meta.removed = next.removed
	}
	if next.exitCode != nil {
		code := *next.exitCode
		meta.exitCode = &code
	}
	meta.isError = next.isError
	if next.lifecycle != "" {
		meta.lifecycle = next.lifecycle
	}
	if next.payloadJSON != "" {
		meta.payloadJSON = next.payloadJSON
	}
	if next.createdAt != "" {
		meta.createdAt = next.createdAt
	}
	if next.metaDirty {
		meta.metaDirty = true
	}
	stream.metaSeq++
	meta.metaSeq = stream.metaSeq
	stream.meta[itemID] = meta
	stream.mu.Unlock()
}

func (s *Service) seedRestoredStreamItem(sessionID, epoch, itemID string, meta streamItemMeta, text string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(itemID) == "" {
		return
	}
	st := s.getOrCreateStream(sessionID, epoch)
	st.mu.Lock()
	if epoch != "" {
		st.epoch = epoch
	}
	meta.rawInput = bytes.Clone(meta.rawInput)
	if meta.exitCode != nil {
		code := *meta.exitCode
		meta.exitCode = &code
	}
	meta.protected = true
	st.metaSeq++
	meta.metaSeq = st.metaSeq
	st.meta[itemID] = meta
	if text != "" {
		st.lastEmittedText[itemID] = text
		st.lastEmittedSeq[itemID] = meta.metaSeq
	}
	st.mu.Unlock()
	st.protectedMu.Lock()
	st.protected[itemID] = struct{}{}
	st.protectedMu.Unlock()
	if text != "" {
		st.coalescer.Seed(itemID, text)
	}
}

func (s *Service) updateStreamTurnID(sessionID, turnItemID string, itemIDs ...string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(turnItemID) == "" || len(itemIDs) == 0 {
		return
	}
	st := s.lookupStream(sessionID)
	if st == nil {
		return
	}
	st.mu.Lock()
	for _, id := range itemIDs {
		if meta, ok := st.meta[id]; ok {
			meta.turnItemID = turnItemID
			st.meta[id] = meta
		}
	}
	st.mu.Unlock()
}

// FlushStream synchronously flushes buffered streaming deltas for sessionID.
func (s *Service) FlushStream(sessionID string) {
	if s == nil {
		return
	}
	if st := s.lookupStream(sessionID); st != nil {
		st.coalescer.FlushAll()
	}
}

// ResetStreamEncoder resets incremental text-append state for sessionID so
// newly attached subscribers receive a full baseline snapshot before suffixes.
func (s *Service) ResetStreamEncoder(sessionID string) {
	st := s.lookupStream(sessionID)
	if st == nil {
		return
	}
	st.emitMu.Lock()
	st.encoder = newDefaultTextAppendEncoder()
	for _, sub := range st.subscribers {
		sub.encoder = newDefaultTextAppendEncoder()
	}
	st.emitMu.Unlock()
}

func (s *Service) forgetStreamItems(sessionID string, itemIDs ...string) {
	if s == nil || len(itemIDs) == 0 {
		return
	}
	st := s.lookupStream(sessionID)
	if st == nil {
		return
	}
	for _, id := range itemIDs {
		if id == "" {
			continue
		}
		st.coalescer.Forget(id)
		st.protectedMu.Lock()
		delete(st.protected, id)
		st.protectedMu.Unlock()
		st.emitMu.Lock()
		st.mu.Lock()
		delete(st.meta, id)
		delete(st.lastEmittedText, id)
		delete(st.lastEmittedSeq, id)
		st.mu.Unlock()
		st.emitMu.Unlock()
	}
}

func (s *Service) closeStream(sessionID string) {
	s.stopExternalSyncPoller(sessionID)
	s.streamMu.Lock()
	st, hasStream := s.streams[sessionID]
	delete(s.streams, sessionID)
	s.streamMu.Unlock()
	if hasStream && st != nil {
		st.coalescer.Close()
	}
}

func (s *Service) closeAllStreams() {
	s.stopAllExternalSyncPollers()
	s.streamMu.Lock()
	streams := make([]*sessionStream, 0, len(s.streams))
	for _, st := range s.streams {
		streams = append(streams, st)
	}
	clear(s.streams)
	s.streamMu.Unlock()

	for _, st := range streams {
		st.coalescer.Close()
	}
}

func (s *Service) emitStreamEventLocked(st *sessionStream, raw chatjournal.WireEvent) {
	if s.opts.EmitWireEvent != nil {
		encoded := st.encoder.Encode(raw)
		s.opts.EmitWireEvent(st.sessionID, encoded)
	}
	for id, sub := range st.subscribers {
		encoded := sub.encoder.Encode(raw)
		if !sub.emit(encoded) {
			delete(st.subscribers, id)
		}
	}
}

func (s *Service) pendingPromptCount(sessionID string) int {
	if s == nil || s.prompts == nil || strings.TrimSpace(sessionID) == "" {
		return 0
	}
	return len(s.prompts.ListPending(sessionID))
}

func (s *Service) enrichWireEvent(sessionID string, ev chatjournal.WireEvent) chatjournal.WireEvent {
	if ev.Type == chatjournal.WireEventEnd || ev.Type == chatjournal.WireEventSessionTitle {
		return ev
	}
	if ev.Compacting == nil {
		if comp, startedAt := s.liveTurnCompactingState(sessionID); comp {
			ev.Compacting = &comp
			if !startedAt.IsZero() {
				ev.CompactingStartedAt = chatjournal.FormatTime(startedAt)
			}
		}
	} else if *ev.Compacting && ev.CompactingStartedAt == "" {
		if comp, startedAt := s.liveTurnCompactingState(sessionID); comp && !startedAt.IsZero() {
			ev.CompactingStartedAt = chatjournal.FormatTime(startedAt)
		}
	}
	if ev.PendingPrompts == 0 {
		ev.PendingPrompts = s.pendingPromptCount(sessionID)
	}
	return ev
}

func (s *Service) emitWireEvent(sessionID string, ev chatjournal.WireEvent) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	ev = s.enrichWireEvent(sessionID, ev)
	st := s.getOrCreateStream(sessionID, ev.Epoch)
	st.emitMu.Lock()
	s.emitStreamEventLocked(st, ev)
	st.emitMu.Unlock()
}

func (s *Service) emitWireBatch(sessionID, epoch string, items []chatjournal.WireItem, running bool) {
	s.emitWireEvent(sessionID, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		Items:       items,
		TurnRunning: running,
	})
}

func (s *Service) emitWireEventAtClearGen(
	sessionID string, expectedClearGen uint64, ev chatjournal.WireEvent,
) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
	ev = s.enrichWireEvent(sessionID, ev)
	st := s.getOrCreateStreamChecked(sessionID, ev.Epoch, true, true, expectedClearGen)
	if st == nil {
		return
	}
	st.emitMu.Lock()
	if !s.isSessionClosed(sessionID) && s.sessionClearGen(sessionID) == expectedClearGen {
		s.emitStreamEventLocked(st, ev)
	}
	st.emitMu.Unlock()
}

func (s *Service) emitWireBatchAtClearGen(
	sessionID, epoch string, expectedClearGen uint64, items []chatjournal.WireItem, running bool,
) {
	s.emitWireEventAtClearGen(sessionID, expectedClearGen, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		Items:       items,
		TurnRunning: running,
	})
}

type sessionTitleWirePayload struct {
	Title  string `json:"title"`
	Source string `json:"source"`
}

func encodeSessionTitlePayload(title, source string) string {
	b, _ := json.Marshal(sessionTitleWirePayload{
		Title:  title,
		Source: source,
	})
	return string(b)
}

func (s *Service) emitSessionTitleEvent(sessionID, epoch, title, source string, running bool) {
	s.emitWireEvent(sessionID, chatjournal.WireEvent{
		Type:        chatjournal.WireEventSessionTitle,
		Epoch:       epoch,
		TurnRunning: running,
		PayloadJSON: encodeSessionTitlePayload(title, source),
	})
}

func (s *Service) emitSessionTitleEventAtClearGen(
	sessionID, epoch string, expectedClearGen uint64, title, source string, running bool,
) {
	s.emitWireEventAtClearGen(sessionID, expectedClearGen, chatjournal.WireEvent{
		Type:        chatjournal.WireEventSessionTitle,
		Epoch:       epoch,
		TurnRunning: running,
		PayloadJSON: encodeSessionTitlePayload(title, source),
	})
}
