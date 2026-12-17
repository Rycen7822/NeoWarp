package journal

import (
	"fmt"
	"strings"
)

const (
	// MaxReplyAppendBases bounds the LRU base table when only textAppend is active.
	MaxReplyAppendBases = 8
	// MaxTextAppendBases bounds the LRU base table when toolOutputAppend is also active.
	MaxTextAppendBases = 16
)

// TextAppendCaps negotiates streaming tail compression on subscribe.
type TextAppendCaps struct {
	TextAppend       bool `json:"text_append,omitempty"`
	ToolOutputAppend bool `json:"tool_output_append,omitempty"`
}

// TextAppend encodes only the new suffix appended after From bytes of base text.
type TextAppend struct {
	From int    `json:"from"`
	Text string `json:"text"`
}

// WireItem represents a renderable journal item carried across subscription frames.
type WireItem struct {
	ItemID         string      `json:"item_id"`
	Kind           ItemKind    `json:"kind"`
	Role           string      `json:"role,omitempty"`
	TurnItemID     string      `json:"turn_item_id,omitempty"`
	LifecycleState string      `json:"lifecycle_state,omitempty"`
	Shortened      bool        `json:"shortened,omitempty"`
	Text           string      `json:"text,omitempty"`
	OutputHead     string      `json:"output_head,omitempty"`
	TextAppend     *TextAppend `json:"text_append,omitempty"`
}

// WireEventType classifies subscription frames.
type WireEventType string

const (
	WireEventSnapshot WireEventType = "snapshot"
	WireEventReset    WireEventType = "reset"
	WireEventBatch    WireEventType = "batch"
	WireEventEnd      WireEventType = "end"
)

// WireEvent is a single subscription event processed symmetrically by sender and reader.
type WireEvent struct {
	Type           WireEventType `json:"type"`
	Epoch          string        `json:"epoch"`
	Items          []WireItem    `json:"items,omitempty"`
	RemovedItemIDs []string      `json:"removed_item_ids,omitempty"`
	TurnRunning    bool          `json:"turn_running,omitempty"`
}

type baseEntry struct {
	text     string
	released bool
	turnID   string
}

type textAppendState struct {
	caps  TextAppendCaps
	epoch string
	bases map[string]*baseEntry
	order []string
}

func newTextAppendState(caps TextAppendCaps) *textAppendState {
	return &textAppendState{
		caps:  caps,
		bases: make(map[string]*baseEntry),
	}
}

func (s *textAppendState) limit() int {
	if s.caps.ToolOutputAppend {
		return MaxTextAppendBases
	}
	return MaxReplyAppendBases
}

func (s *textAppendState) clear() {
	s.bases = make(map[string]*baseEntry)
	s.order = nil
}

func (s *textAppendState) remove(itemID string) {
	if _, ok := s.bases[itemID]; !ok {
		return
	}
	delete(s.bases, itemID)
	for i, id := range s.order {
		if id == itemID {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

func (s *textAppendState) note(item WireItem) {
	s.remove(item.ItemID)
	text, ok := growingWireText(item, s.caps)
	if !ok || wireItemFinished(item) {
		return
	}
	s.bases[item.ItemID] = &baseEntry{
		text:   text,
		turnID: item.TurnItemID,
	}
	s.order = append(s.order, item.ItemID)
	for len(s.order) > s.limit() {
		oldest := s.order[0]
		s.order = s.order[1:]
		delete(s.bases, oldest)
	}
}

func (s *textAppendState) release(turnIDs map[string]struct{}) {
	for _, entry := range s.bases {
		if turnIDs == nil {
			entry.text = ""
			entry.released = true
			continue
		}
		if _, match := turnIDs[entry.turnID]; match {
			entry.text = ""
			entry.released = true
		}
	}
}

func (s *textAppendState) baseFor(itemID string) (string, bool) {
	entry, ok := s.bases[itemID]
	if !ok || entry.released {
		return "", false
	}
	return entry.text, true
}

func growingWireText(item WireItem, caps TextAppendCaps) (string, bool) {
	if item.Shortened {
		return "", false
	}
	if item.Kind == ItemKindToolCall {
		if !caps.ToolOutputAppend {
			return "", false
		}
		return item.OutputHead, true
	}
	if item.Kind == ItemKindMessage && (item.Role == "assistant" || item.Role == "reasoning") {
		return item.Text, true
	}
	return "", false
}

func wireItemFinished(item WireItem) bool {
	switch item.Kind {
	case ItemKindToolCall:
		return item.LifecycleState != "" && item.LifecycleState != "running"
	case ItemKindMessage:
		return item.LifecycleState == "completed" || item.LifecycleState == "failed" ||
			item.LifecycleState == "interrupted"
	default:
		return true
	}
}

func withWireText(item WireItem, text string) WireItem {
	if item.Kind == ItemKindToolCall {
		item.OutputHead = text
		return item
	}
	item.Text = text
	return item
}

// TextAppendEncoder compresses growing assistant/reasoning messages and running
// tool output heads on the host side of a subscription stream.
type TextAppendEncoder struct {
	state *textAppendState
}

// NewTextAppendEncoder creates a host-side compressor with caps.
func NewTextAppendEncoder(caps TextAppendCaps) *TextAppendEncoder {
	return &TextAppendEncoder{state: newTextAppendState(caps)}
}

// Encode transforms a WireEvent, replacing growing text with TextAppend suffixes
// when the item extends the encoder's synchronized LRU base.
func (e *TextAppendEncoder) Encode(ev WireEvent) WireEvent {
	if !e.state.caps.TextAppend || ev.Type == WireEventEnd {
		return ev
	}
	if ev.Type == WireEventSnapshot || ev.Type == WireEventReset {
		e.state.clear()
		e.state.epoch = ev.Epoch
		for _, item := range ev.Items {
			e.state.note(item)
		}
		if !ev.TurnRunning && !hasRunningTurn(ev.Items) {
			e.state.release(nil)
		}
		return ev
	}
	if ev.Epoch != e.state.epoch {
		e.state.clear()
		e.state.epoch = ev.Epoch
	}
	for _, id := range ev.RemovedItemIDs {
		e.state.remove(id)
	}
	out := ev
	out.Items = make([]WireItem, len(ev.Items))
	endedTurns := make(map[string]struct{})
	for i, item := range ev.Items {
		wire := item
		if base, ok := e.state.baseFor(item.ItemID); ok {
			if full, growable := growingWireText(item, e.state.caps); growable &&
				len(full) >= len(base) && strings.HasPrefix(full, base) {
				wire = withWireText(item, "")
				wire.TextAppend = &TextAppend{
					From: len(base),
					Text: full[len(base):],
				}
			}
		}
		out.Items[i] = wire
		e.state.note(item)
		if item.Kind == ItemKindTurn && item.LifecycleState != "running" {
			endedTurns[item.ItemID] = struct{}{}
		}
	}
	if len(endedTurns) > 0 {
		e.state.release(endedTurns)
	}
	return out
}

// TextAppendDecoder reconstructs full items from compressed subscription frames.
type TextAppendDecoder struct {
	state *textAppendState
}

// NewTextAppendDecoder creates a client-side decoder matching encoder caps.
func NewTextAppendDecoder(caps TextAppendCaps) *TextAppendDecoder {
	return &TextAppendDecoder{state: newTextAppendState(caps)}
}

// Decode restores full text on compressed items. Returns ErrTextAppendMismatch
// when an append frame cannot attach to the reader's base so caller can resync.
func (d *TextAppendDecoder) Decode(ev WireEvent) (WireEvent, error) {
	if !d.state.caps.TextAppend || ev.Type == WireEventEnd {
		return ev, nil
	}
	if ev.Type == WireEventSnapshot || ev.Type == WireEventReset {
		d.state.clear()
		d.state.epoch = ev.Epoch
		for _, item := range ev.Items {
			d.state.note(item)
		}
		return ev, nil
	}
	if ev.Epoch != d.state.epoch {
		d.state.clear()
		d.state.epoch = ev.Epoch
	}
	for _, id := range ev.RemovedItemIDs {
		d.state.remove(id)
	}
	out := ev
	out.Items = make([]WireItem, len(ev.Items))
	for i, item := range ev.Items {
		restored := item
		if item.TextAppend != nil {
			base, ok := d.state.baseFor(item.ItemID)
			curText, growable := growingWireText(item, d.state.caps)
			if !ok || !growable || curText != "" || len(base) != item.TextAppend.From {
				return WireEvent{}, fmt.Errorf(
					"%w: item=%s got_from=%d have_base=%v base_len=%d",
					ErrTextAppendMismatch, item.ItemID, item.TextAppend.From, ok, len(base),
				)
			}
			restored = withWireText(item, base+item.TextAppend.Text)
			restored.TextAppend = nil
		}
		out.Items[i] = restored
		d.state.note(restored)
	}
	return out, nil
}

func hasRunningTurn(items []WireItem) bool {
	for _, it := range items {
		if it.Kind == ItemKindTurn && it.LifecycleState == "running" {
			return true
		}
	}
	return false
}
