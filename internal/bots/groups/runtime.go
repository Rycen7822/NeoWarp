package groups

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	handoffExcerptBefore = 1000
	handoffExcerptAfter  = 3000
)

// TurnDeliverer dispatches queued group turns to member bots and cancels active turns on Stop.
type TurnDeliverer interface {
	Deliver(ctx context.Context, group Group, msg Message, handoff PendingHandoff) error
	Cancel(ctx context.Context, groupID, botID string) error
}

// BotLookup resolves current local BotRef metadata (name, paused state) for member bot IDs.
type BotLookup func(ctx context.Context, botIDs []string) ([]BotRef, error)

// SendOwnerMessageRequest specifies an owner post into a local bot group.
type SendOwnerMessageRequest struct {
	GroupID          string
	ThreadID         string
	OperationID      string
	MessageID        string
	ExpectedRevision int64
	Body             string
	FollowUpCutIn    bool
}

// SendResult reports the stored owner message and any queued/dispatched member handoffs.
type SendResult struct {
	Message Message
	Deduped bool
	Queued  []PendingHandoff
}

// BotReplyRequest supplies a completed member bot reply for @mention handoff chaining.
type BotReplyRequest struct {
	GroupID           string
	ThreadID          string
	OperationID       string
	SourceOperationID string
	RootMessageID     string
	RootSequence      int64
	SpeakerBotID      string
	ReplyText         string
}

// HandoffResult reports the stored bot reply and any downstream bots woken by @mentions.
type HandoffResult struct {
	Message        Message
	StoppedByOwner bool
	Woken          []PendingHandoff
}

// StopResult summarizes the atomic one-click Stop outcome for a group.
type StopResult struct {
	WatermarkSequence int64
	Revision          int64
	CanceledPending   []PendingHandoff
	CanceledBots      []string
}

// Runtime coordinates per-group serialized sends, @mention handoff chaining,
// already-mailed deduplication, owner follow-up cut-ins, and one-click Stop.
type Runtime struct {
	store     *Store
	lookup    BotLookup
	deliverer TurnDeliverer

	mu         sync.Mutex
	groupLocks map[string]*sync.Mutex
	mailed     map[string]map[string]bool
	handedOff  map[string]bool
}

// NewRuntime constructs a local Bot Group Runtime over store, lookup, and optional deliverer.
func NewRuntime(store *Store, lookup BotLookup, deliverer TurnDeliverer) *Runtime {
	return &Runtime{
		store:      store,
		lookup:     lookup,
		deliverer:  deliverer,
		groupLocks: make(map[string]*sync.Mutex),
		mailed:     make(map[string]map[string]bool),
		handedOff:  make(map[string]bool),
	}
}

// Store returns the underlying local group Store.
func (r *Runtime) Store() *Store {
	return r.store
}

// NoteMailed records that sourceOperationID already mailed targetBotID directly
// so a subsequent @targetBotID mention in the same reply does not wake it twice.
func (r *Runtime) NoteMailed(sourceOperationID, targetBotID string) {
	if sourceOperationID == "" || targetBotID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mailed[sourceOperationID] == nil {
		r.mailed[sourceOperationID] = make(map[string]bool)
	}
	r.mailed[sourceOperationID][targetBotID] = true
}

// SendOwnerMessage resolves target bots (explicit @mentions or ReplyMode),
// persists the message idempotently, optionally cuts in ahead of prior queued
// handoffs when FollowUpCutIn is set, enqueues bot_group_pending rows, and
// dispatches them through the configured TurnDeliverer.
func (r *Runtime) SendOwnerMessage(ctx context.Context, req SendOwnerMessageRequest) (SendResult, error) {
	unlock := r.lockGroup(req.GroupID)
	defer unlock()

	group, err := r.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return SendResult{}, err
	}
	if req.ExpectedRevision > 0 && group.Revision != req.ExpectedRevision {
		return SendResult{}, ErrRevisionConflict
	}
	members, err := r.resolveMembers(ctx, group.MemberBotIDs)
	if err != nil {
		return SendResult{}, err
	}
	audience, err := ResolveOwnerAudience(req.Body, members, group.ReplyMode)
	if err != nil {
		return SendResult{}, err
	}

	msg, deduped, err := r.store.AppendMessageIdempotent(ctx, AppendMessageRequest{
		OperationID: req.OperationID,
		MessageID:   req.MessageID,
		GroupID:     group.ID,
		ThreadID:    req.ThreadID,
		SenderKind:  "owner",
		SenderID:    "owner",
		Body:        req.Body,
		Mentions:    audience,
		Payload:     map[string]any{"follow_up_cut_in": req.FollowUpCutIn},
	})
	if err != nil {
		return SendResult{}, err
	}
	if deduped {
		return SendResult{Message: msg, Deduped: true}, nil
	}

	if req.FollowUpCutIn {
		if _, err := r.store.CancelPendingForGroup(ctx, group.ID, ""); err != nil {
			return SendResult{}, err
		}
	}

	activeByID := make(map[string]bool, len(members))
	for _, m := range members {
		if !m.Paused {
			activeByID[m.ID] = true
		}
	}

	var queued []PendingHandoff
	for _, botID := range audience {
		if !activeByID[botID] {
			continue
		}
		if group.StoppedThrough[botID] >= msg.Sequence {
			continue
		}
		handoff := PendingHandoff{
			OperationID: fmt.Sprintf("turn:%s:%s", msg.ID, botID),
			GroupID:     group.ID,
			BotID:       botID,
			Context: PendingContext{
				ThreadID:        req.ThreadID,
				RootMessageID:   msg.ID,
				RootSequence:    msg.Sequence,
				SourceMessageID: msg.ID,
				Excerpt:         sliceContextExcerpt(req.Body, 0),
			},
			CreatedAt: msg.CreatedAt,
		}
		if err := r.store.EnqueuePending(ctx, handoff); err != nil {
			return SendResult{}, err
		}
		queued = append(queued, handoff)
	}

	if err := r.dispatchQueuedLocked(ctx, group, msg, queued); err != nil {
		return SendResult{Message: msg, Queued: queued}, err
	}
	return SendResult{Message: msg, Queued: queued}, nil
}

// HandleBotReply persists a member's reply and wakes any downstream @mentioned
// local bots under the same RootSequence, strictly obeying owner Stop watermarks,
// BlankMarkdownCode filtering, and already-mailed deduplication.
func (r *Runtime) HandleBotReply(ctx context.Context, req BotReplyRequest) (HandoffResult, error) {
	unlock := r.lockGroup(req.GroupID)
	defer unlock()

	group, err := r.store.GetGroup(ctx, req.GroupID)
	if err != nil {
		return HandoffResult{}, err
	}
	members, err := r.resolveMembers(ctx, group.MemberBotIDs)
	if err != nil {
		return HandoffResult{}, err
	}

	alreadyMailed := r.snapshotMailed(req.SourceOperationID)
	handoffs := ExtractReplyHandoffs(req.ReplyText, members, req.SpeakerBotID, alreadyMailed)
	mentionIDs := make([]string, len(handoffs))
	for i, h := range handoffs {
		mentionIDs[i] = h.BotID
	}

	msg, deduped, err := r.store.AppendMessageIdempotent(ctx, AppendMessageRequest{
		OperationID: req.OperationID,
		GroupID:     group.ID,
		ThreadID:    req.ThreadID,
		SenderKind:  "bot",
		SenderID:    req.SpeakerBotID,
		Body:        req.ReplyText,
		Mentions:    mentionIDs,
		Payload: map[string]any{
			"root_message_id": req.RootMessageID,
			"root_sequence":   req.RootSequence,
		},
	})
	if err != nil {
		return HandoffResult{}, err
	}

	dedupeKey := req.SourceOperationID
	if dedupeKey == "" {
		dedupeKey = msg.ID
	}
	if deduped || r.markHandedOffOnce(dedupeKey) {
		return HandoffResult{Message: msg}, nil
	}

	rootSeq := req.RootSequence
	if rootSeq <= 0 {
		rootSeq = msg.Sequence
	}
	if group.StoppedThrough[req.SpeakerBotID] >= rootSeq {
		return HandoffResult{Message: msg, StoppedByOwner: true}, nil
	}

	var woken []PendingHandoff
	for _, target := range handoffs {
		if group.StoppedThrough[target.BotID] >= rootSeq {
			continue
		}
		pending := PendingHandoff{
			OperationID: fmt.Sprintf("handoff:%s:%s", dedupeKey, target.BotID),
			GroupID:     group.ID,
			BotID:       target.BotID,
			Context: PendingContext{
				ThreadID:          req.ThreadID,
				RootMessageID:     req.RootMessageID,
				RootSequence:      rootSeq,
				SourceMessageID:   msg.ID,
				SourceOperationID: dedupeKey,
				RequesterBotID:    req.SpeakerBotID,
				Excerpt:           sliceContextExcerpt(req.ReplyText, target.Offset),
			},
			CreatedAt: msg.CreatedAt,
		}
		if err := r.store.EnqueuePending(ctx, pending); err != nil {
			return HandoffResult{}, err
		}
		woken = append(woken, pending)
	}

	if err := r.dispatchQueuedLocked(ctx, group, msg, woken); err != nil {
		return HandoffResult{Message: msg, Woken: woken}, err
	}
	return HandoffResult{Message: msg, Woken: woken}, nil
}

// Stop atomically advances the group's owner Stop sequence watermark, cancels
// all queued bot_group_pending handoffs, and signals the TurnDeliverer to cancel
// running member turns so the entire @mention chain terminates cleanly.
func (r *Runtime) Stop(ctx context.Context, groupID, botID string) (StopResult, error) {
	unlock := r.lockGroup(groupID)
	defer unlock()

	latestSeq, err := r.store.LatestSequence(ctx, groupID, "")
	if err != nil {
		return StopResult{}, err
	}
	updated, err := r.store.AdvanceStopWatermark(ctx, groupID, botID, latestSeq)
	if err != nil {
		return StopResult{}, err
	}
	canceledPending, err := r.store.CancelPendingForGroup(ctx, groupID, botID)
	if err != nil {
		return StopResult{}, err
	}

	targets := updated.MemberBotIDs
	if botID != "" {
		targets = []string{botID}
	}
	canceledBots := make([]string, 0, len(targets))
	for _, memberID := range targets {
		canceledBots = append(canceledBots, memberID)
		if r.deliverer != nil {
			_ = r.deliverer.Cancel(ctx, groupID, memberID)
		}
	}

	return StopResult{
		WatermarkSequence: latestSeq,
		Revision:          updated.Revision,
		CanceledPending:   canceledPending,
		CanceledBots:      canceledBots,
	}, nil
}

// ResumePending replays queued bot_group_pending rows whose RootSequence postdates
// the member's Stop watermark and purges rows cut off by a prior Stop.
func (r *Runtime) ResumePending(ctx context.Context, groupID string) (int, error) {
	unlock := r.lockGroup(groupID)
	defer unlock()

	group, err := r.store.GetGroup(ctx, groupID)
	if err != nil {
		return 0, err
	}
	pending, err := r.store.ListPending(ctx, groupID)
	if err != nil {
		return 0, err
	}
	dispatched := 0
	for _, h := range pending {
		if group.StoppedThrough[h.BotID] >= h.Context.RootSequence {
			_ = r.store.DeletePending(ctx, h.OperationID)
			continue
		}
		if r.deliverer == nil {
			continue
		}
		if err := r.deliverer.Deliver(ctx, group, Message{
			ID:       h.Context.SourceMessageID,
			GroupID:  group.ID,
			ThreadID: h.Context.ThreadID,
			Body:     h.Context.Excerpt,
		}, h); err != nil {
			return dispatched, err
		}
		if err := r.store.DeletePending(ctx, h.OperationID); err != nil {
			return dispatched, err
		}
		dispatched++
	}
	return dispatched, nil
}

func (r *Runtime) dispatchQueuedLocked(ctx context.Context, group Group, msg Message, items []PendingHandoff) error {
	if r.deliverer == nil {
		return nil
	}
	for _, h := range items {
		if group.StoppedThrough[h.BotID] >= h.Context.RootSequence {
			_ = r.store.DeletePending(ctx, h.OperationID)
			continue
		}
		if err := r.deliverer.Deliver(ctx, group, msg, h); err != nil {
			return err
		}
		if err := r.store.DeletePending(ctx, h.OperationID); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) resolveMembers(ctx context.Context, botIDs []string) ([]BotRef, error) {
	if r.lookup != nil {
		return r.lookup(ctx, botIDs)
	}
	out := make([]BotRef, len(botIDs))
	for i, id := range botIDs {
		out[i] = BotRef{ID: id, Name: id}
	}
	return out, nil
}

func (r *Runtime) lockGroup(groupID string) func() {
	r.mu.Lock()
	l := r.groupLocks[groupID]
	if l == nil {
		l = &sync.Mutex{}
		r.groupLocks[groupID] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

func (r *Runtime) snapshotMailed(sourceOpID string) map[string]bool {
	if sourceOpID == "" {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	src := r.mailed[sourceOpID]
	if len(src) == 0 {
		return nil
	}
	cp := make(map[string]bool, len(src))
	for _, id := range sortedBotIDs(src) {
		cp[id] = true
	}
	return cp
}

func (r *Runtime) markHandedOffOnce(key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handedOff[key] {
		return true
	}
	r.handedOff[key] = true
	return false
}

func sliceContextExcerpt(text string, mentionOffset int) string {
	if mentionOffset < 0 {
		mentionOffset = 0
	}
	if mentionOffset > len(text) {
		mentionOffset = len(text)
	}
	from := mentionOffset - handoffExcerptBefore
	if from < 0 {
		from = 0
	}
	for from > 0 && from < len(text) && !utf8.RuneStart(text[from]) {
		from++
	}
	to := mentionOffset + handoffExcerptAfter
	if to > len(text) {
		to = len(text)
	}
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to--
	}
	var b strings.Builder
	if from > 0 {
		b.WriteString("…")
	}
	b.WriteString(text[from:to])
	if to < len(text) {
		b.WriteString("…")
	}
	return b.String()
}
