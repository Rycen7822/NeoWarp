package chat

import (
	"context"
	"fmt"
	"strings"
	"sync"

	chatjournal "github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

type streamItemMeta struct {
	kind       chatjournal.ItemKind
	role       string
	turnItemID string
	toolName   string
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

func (s *Service) getOrCreateStream(sessionID, epoch string) *sessionStream {
	s.streamMu.Lock()
	defer s.streamMu.Unlock()
	if st, ok := s.streams[sessionID]; ok {
		if epoch != "" {
			st.mu.Lock()
			st.epoch = epoch
			st.mu.Unlock()
		}
		return st
	}
	st := &sessionStream{
		sessionID:       sessionID,
		epoch:           epoch,
		meta:            make(map[string]streamItemMeta),
		lastEmittedText: make(map[string]string),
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
			st.emitMu.Lock()
			defer st.emitMu.Unlock()
			st.mu.Lock()
			meta := st.meta[itemID]
			curEpoch := st.epoch
			if prev, emittedBefore := st.lastEmittedText[itemID]; emittedBefore && prev == snap.Text {
				st.mu.Unlock()
				return true
			}
			st.lastEmittedText[itemID] = snap.Text
			st.mu.Unlock()

			wire := chatjournal.WireItem{
				ItemID:         itemID,
				Kind:           meta.kind,
				Role:           meta.role,
				TurnItemID:     meta.turnItemID,
				LifecycleState: "running",
			}
			if wire.Kind == chatjournal.ItemKindToolCall {
				wire.OutputHead = snap.Text
				wire.ToolName = meta.toolName
			} else {
				wire.Text = snap.Text
			}
			s.emitStreamEventLocked(st, chatjournal.WireEvent{
				Type:        chatjournal.WireEventBatch,
				Epoch:       curEpoch,
				Items:       []chatjournal.WireItem{wire},
				TurnRunning: true,
			})
			return true
		},
	})
	s.streams[sessionID] = st
	return st
}

// SubscribeWire attaches a subscriber to sessionID with an isolated
// TextAppendEncoder. Re-subscribing with the same subscriberID resets only
// that subscriber's encoder. Returning false from emit auto-prunes it.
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
}

// UnsubscribeWire removes a previously registered wire subscriber from sessionID.
func (s *Service) UnsubscribeWire(sessionID, subscriberID string) {
	if s == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(subscriberID) == "" {
		return
	}
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
	if st == nil {
		return
	}
	st.emitMu.Lock()
	delete(st.subscribers, subscriberID)
	st.emitMu.Unlock()
}

// PublishDelta appends streaming text for a chat item into the session's
// 60ms coalescer and emits textAppend/toolOutputAppend frames via EmitWireEvent.
func (s *Service) PublishDelta(
	ctx context.Context,
	sessionID, epoch, itemID string,
	kind chatjournal.ItemKind,
	role, turnItemID, delta string,
) error {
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
	stream := s.getOrCreateStream(sessionID, epoch)
	stream.mu.Lock()
	stream.epoch = epoch
	prev := stream.meta[itemID]
	stream.meta[itemID] = streamItemMeta{
		kind:       kind,
		role:       role,
		turnItemID: turnItemID,
		toolName:   prev.toolName,
	}
	stream.mu.Unlock()
	if !stream.coalescer.Append(itemID, delta) {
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

func (s *Service) setStreamToolName(sessionID, epoch, itemID, toolName string) {
	if strings.TrimSpace(toolName) == "" {
		return
	}
	stream := s.getOrCreateStream(sessionID, epoch)
	stream.mu.Lock()
	meta := stream.meta[itemID]
	meta.toolName = toolName
	stream.meta[itemID] = meta
	stream.mu.Unlock()
}

// FlushStream synchronously flushes buffered streaming deltas for sessionID.
func (s *Service) FlushStream(sessionID string) {
	if s == nil {
		return
	}
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
	if st != nil {
		st.coalescer.FlushAll()
	}
}

// ResetStreamEncoder resets incremental text-append state for sessionID so
// newly attached subscribers receive a full baseline snapshot before suffixes.
func (s *Service) ResetStreamEncoder(sessionID string) {
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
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
	s.streamMu.Lock()
	st := s.streams[sessionID]
	s.streamMu.Unlock()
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
		st.mu.Lock()
		delete(st.meta, id)
		delete(st.lastEmittedText, id)
		st.mu.Unlock()
	}
}

func (s *Service) closeStream(sessionID string) {
	s.streamMu.Lock()
	st, hasStream := s.streams[sessionID]
	delete(s.streams, sessionID)
	s.streamMu.Unlock()
	if hasStream && st != nil {
		st.coalescer.Close()
	}
}

func (s *Service) closeAllStreams() {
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

func (s *Service) emitWireEvent(sessionID string, ev chatjournal.WireEvent) {
	if s == nil || strings.TrimSpace(sessionID) == "" {
		return
	}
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
