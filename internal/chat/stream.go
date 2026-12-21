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

type sessionStream struct {
	mu        sync.Mutex
	sessionID string
	epoch     string
	meta      map[string]streamItemMeta
	encoder   *chatjournal.TextAppendEncoder
	coalescer *chatjournal.DeltaCoalescer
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
		sessionID: sessionID,
		epoch:     epoch,
		meta:      make(map[string]streamItemMeta),
		encoder: chatjournal.NewTextAppendEncoder(chatjournal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		}),
	}
	st.coalescer = chatjournal.NewDeltaCoalescer(chatjournal.DeltaCoalescerOptions{
		Window: chatjournal.DefaultCoalesceWindow,
		Emit: func(itemID string, snap chatjournal.DeltaSnapshot) bool {
			st.mu.Lock()
			meta := st.meta[itemID]
			curEpoch := st.epoch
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
			encoded := st.encoder.Encode(chatjournal.WireEvent{
				Type:        chatjournal.WireEventBatch,
				Epoch:       curEpoch,
				Items:       []chatjournal.WireItem{wire},
				TurnRunning: true,
			})
			st.mu.Unlock()
			s.emitWireEvent(sessionID, encoded)
			return true
		},
	})
	s.streams[sessionID] = st
	return st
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
	if st, ok := s.streams[sessionID]; ok {
		st.mu.Lock()
		st.encoder = chatjournal.NewTextAppendEncoder(chatjournal.TextAppendCaps{
			TextAppend:       true,
			ToolOutputAppend: true,
		})
		st.mu.Unlock()
	}
	s.streamMu.Unlock()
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
		st.mu.Lock()
		delete(st.meta, id)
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

func (s *Service) emitWireEvent(sessionID string, ev chatjournal.WireEvent) {
	if s.opts.EmitWireEvent == nil {
		return
	}
	s.opts.EmitWireEvent(sessionID, ev)
}

func (s *Service) emitWireBatch(sessionID, epoch string, items []chatjournal.WireItem, running bool) {
	s.emitWireEvent(sessionID, chatjournal.WireEvent{
		Type:        chatjournal.WireEventBatch,
		Epoch:       epoch,
		Items:       items,
		TurnRunning: running,
	})
}
