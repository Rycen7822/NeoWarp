package groups

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	handoffExcerptBefore = 1000
	handoffExcerptAfter  = 3000
	// MaxMentionChainHops caps bot-to-bot @mention handoff depth per RootSequence.
	MaxMentionChainHops    = 4
	maxRuntimeDedupEntries = 1024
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

	mu             sync.Mutex
	groupLocks     map[string]*sync.Mutex
	mailed         map[string]map[string]bool
	mailedOrder    []string
	handedOff      map[string]bool
	handedOffOrder []string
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
	r.recordMailedInMemory(sourceOperationID, targetBotID)
	if r.store != nil {
		_ = r.store.RecordMailed(context.Background(), "", sourceOperationID, targetBotID)
	}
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
				Hop:             0,
			},
			CreatedAt: msg.CreatedAt,
		}
		if err := r.enqueuePendingLocked(ctx, msg.ID, handoff); err != nil {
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
	speakerID := strings.TrimSpace(req.SpeakerBotID)
	if speakerID == "" || !slices.Contains(group.MemberBotIDs, speakerID) {
		return HandoffResult{}, ErrSpeakerNotActiveMember
	}
	speakerActive := false
	for _, m := range members {
		if m.ID == speakerID && !m.Paused {
			speakerActive = true
			break
		}
	}
	if !speakerActive {
		return HandoffResult{}, ErrSpeakerNotActiveMember
	}

	alreadyMailed := r.loadMailed(ctx, req.SourceOperationID)
	for _, botID := range sortedBotIDs(alreadyMailed) {
		if err := r.store.RecordMailed(ctx, group.ID, req.SourceOperationID, botID); err != nil {
			return HandoffResult{}, err
		}
	}
	handoffs := ExtractReplyHandoffs(req.ReplyText, members, req.SpeakerBotID, alreadyMailed)
	mentionIDs := make([]string, len(handoffs))
	for i, h := range handoffs {
		mentionIDs[i] = h.BotID
	}

	chainState, err := r.store.LoadMentionChainState(ctx, group.ID, req.RootSequence, req.SourceOperationID)
	if err != nil {
		return HandoffResult{}, err
	}
	currentHop := chainState.PriorCount
	chain := append([]string(nil), chainState.PriorSpeakers...)
	if chainState.HasParent {
		currentHop = chainState.ParentHop
		chain = append([]string(nil), chainState.ChainBotIDs...)
	}
	if req.SpeakerBotID != "" && !slices.Contains(chain, req.SpeakerBotID) {
		chain = append(chain, req.SpeakerBotID)
	}
	visited := make(map[string]bool, len(chain)+len(chainState.PriorSpeakers)+len(chainState.WokenBotIDs)+1)
	for _, id := range chain {
		visited[id] = true
	}
	for _, id := range chainState.PriorSpeakers {
		visited[id] = true
	}
	for _, id := range chainState.WokenBotIDs {
		visited[id] = true
	}
	if req.SpeakerBotID != "" {
		visited[req.SpeakerBotID] = true
	}

	var candidateHandoffs []ReplyHandoff
	var wokenOps []string
	var wokenBotIDs []string
	speakerStopped := req.RootSequence > 0 && group.StoppedThrough[req.SpeakerBotID] >= req.RootSequence
	if currentHop < MaxMentionChainHops && !speakerStopped {
		for _, target := range handoffs {
			if visited[target.BotID] {
				continue
			}
			if req.RootSequence > 0 && group.StoppedThrough[target.BotID] >= req.RootSequence {
				continue
			}
			candidateHandoffs = append(candidateHandoffs, target)
			wokenBotIDs = append(wokenBotIDs, target.BotID)
			if req.SourceOperationID != "" {
				wokenOps = append(wokenOps, fmt.Sprintf("handoff:%s:%s", req.SourceOperationID, target.BotID))
			}
		}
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
			"root_message_id":     req.RootMessageID,
			"root_sequence":       req.RootSequence,
			"source_operation_id": req.SourceOperationID,
			"hop":                 currentHop,
			"chain_bot_ids":       chain,
			"mailed_bot_ids":      sortedBotIDs(alreadyMailed),
			"woken_ops":           wokenOps,
			"woken_bot_ids":       wokenBotIDs,
		},
	})
	if err != nil {
		return HandoffResult{}, err
	}

	dedupeKey := req.SourceOperationID
	if dedupeKey == "" {
		dedupeKey = msg.ID
	}
	alreadyHandedOff, err := r.markHandedOffOnce(ctx, group.ID, dedupeKey, msg.ID)
	if err != nil {
		return HandoffResult{}, err
	}
	if deduped || alreadyHandedOff {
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
	for _, target := range candidateHandoffs {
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
				Hop:               currentHop + 1,
				ChainBotIDs:       append([]string(nil), chain...),
			},
			CreatedAt: msg.CreatedAt,
		}
		if err := r.enqueuePendingLocked(ctx, msg.ID, pending); err != nil {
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
	members, err := r.resolveMembers(ctx, group.MemberBotIDs)
	if err != nil {
		return 0, err
	}
	memberByID := make(map[string]BotRef, len(members))
	for _, m := range members {
		memberByID[m.ID] = m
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
		member, exists := memberByID[h.BotID]
		if !slices.Contains(group.MemberBotIDs, h.BotID) || !exists {
			_ = r.store.DeletePending(ctx, h.OperationID)
			continue
		}
		if member.Paused {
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

func (r *Runtime) enqueuePendingLocked(ctx context.Context, msgID string, handoff PendingHandoff) error {
	if err := r.store.RegisterPendingOpGroup(ctx, handoff.OperationID, handoff.GroupID, msgID); err != nil {
		return err
	}
	return r.store.EnqueuePending(ctx, handoff)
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

func (r *Runtime) recordMailedInMemory(sourceOpID, targetBotID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.mailed[sourceOpID] == nil {
		r.mailed[sourceOpID] = make(map[string]bool)
		r.mailedOrder = append(r.mailedOrder, sourceOpID)
		for len(r.mailedOrder) > maxRuntimeDedupEntries {
			oldest := r.mailedOrder[0]
			r.mailedOrder = r.mailedOrder[1:]
			delete(r.mailed, oldest)
		}
	}
	r.mailed[sourceOpID][targetBotID] = true
}

func (r *Runtime) loadMailed(ctx context.Context, sourceOpID string) map[string]bool {
	if sourceOpID == "" {
		return nil
	}
	cp := make(map[string]bool)
	r.mu.Lock()
	if src := r.mailed[sourceOpID]; len(src) > 0 {
		for _, id := range sortedBotIDs(src) {
			cp[id] = true
		}
	}
	r.mu.Unlock()
	if r.store != nil {
		if persisted, err := r.store.ListMailed(ctx, sourceOpID); err == nil {
			for _, id := range persisted {
				if id != "" {
					cp[id] = true
				}
			}
		}
	}
	if len(cp) == 0 {
		return nil
	}
	return cp
}

func (r *Runtime) markHandedOffOnce(ctx context.Context, groupID, key, msgID string) (bool, error) {
	if r.store != nil && groupID != "" {
		already, err := r.store.MarkHandedOff(ctx, groupID, key, msgID)
		if err != nil {
			return false, err
		}
		r.recordHandedOffInMemory(key)
		return already, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handedOff[key] {
		return true, nil
	}
	r.recordHandedOffLocked(key)
	return false, nil
}

func (r *Runtime) recordHandedOffInMemory(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recordHandedOffLocked(key)
}

func (r *Runtime) recordHandedOffLocked(key string) {
	if r.handedOff[key] {
		return
	}
	r.handedOff[key] = true
	r.handedOffOrder = append(r.handedOffOrder, key)
	for len(r.handedOffOrder) > maxRuntimeDedupEntries {
		oldest := r.handedOffOrder[0]
		r.handedOffOrder = r.handedOffOrder[1:]
		delete(r.handedOff, oldest)
	}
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
