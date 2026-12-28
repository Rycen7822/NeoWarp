package handoff

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/journal"
)

// ForkTier identifies the 3-tier /fork execution mode: checkpoint -> tip -> portable.
type ForkTier string

const (
	ForkTierCheckpoint ForkTier = "checkpoint"
	ForkTierTip        ForkTier = "tip"
	ForkTierPortable   ForkTier = "portable"
)

var (
	ErrForkUnsupported        = errors.New("handoff: fork unsupported")
	ErrForkTurnActive         = errors.New("handoff: can only fork a finished response")
	ErrForkContextUnconfirmed = errors.New("handoff: source has unconfirmed clear or rewind")
	ErrSideChatTextOnly       = errors.New("handoff: side chats take plain text only")
	ErrSideChatNoReply        = errors.New("handoff: side chat available after the first finished reply")
	ErrSideChatReplyRunning   = errors.New("handoff: side chat available when current reply finishes")
)

type ForkCapability struct {
	Preferred             ForkTier
	AllowPortableFallback bool
	NativeCheckpointReach func(itemID string) bool
}

type ForkRequest struct {
	SourceSessionID  string
	NewSessionID     string
	ThroughItemID    string
	Capability       ForkCapability
	NativeForkCopy   func(ctx context.Context, resolvedSessionID, resolvedItemID string, tier ForkTier) (string, error)
	HasPendingClear  bool
	HasPendingRewind bool
}

type ForkResult struct {
	NewSessionID      string
	ResolvedSourceID  string
	ResolvedThroughID string
	Tier              ForkTier
	ProviderSessionID string
	CopiedItemCount   int
	UsedAncestorChain bool
}

// ExecuteFork runs 3-tier /fork fallback (checkpoint -> tip -> portable) with
// ancestor chaining, validates finished-turn invariants, and writes atomically to SQLite.
func ExecuteFork(ctx context.Context, db *sql.DB, nowFn func() time.Time, req ForkRequest) (ForkResult, error) {
	if db == nil || req.SourceSessionID == "" || req.NewSessionID == "" || req.ThroughItemID == "" {
		return ForkResult{}, ErrInvalidArgument
	}
	if req.SourceSessionID == req.NewSessionID {
		return ForkResult{}, ErrInvalidArgument
	}
	if req.HasPendingClear || req.HasPendingRewind {
		return ForkResult{}, ErrForkContextUnconfirmed
	}
	if req.Capability.Preferred == "" {
		return ForkResult{}, ErrForkUnsupported
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	directSess, directState, directItems, err := loadForkSource(ctx, db, req.SourceSessionID)
	if err != nil {
		return ForkResult{}, err
	}
	directTargetIdx := findItemIndex(directItems, req.ThroughItemID)
	if directTargetIdx < 0 {
		return ForkResult{}, ErrNotFound
	}
	directTarget := directItems[directTargetIdx]
	if isItemInActiveTurn(directTarget, directState.ActiveTurnItemID) {
		return ForkResult{}, ErrForkTurnActive
	}
	directRetained := directItems[:directTargetIdx+1]

	resolvedSessionID := req.SourceSessionID
	resolvedItemID := req.ThroughItemID
	usedAncestor := false
	visited := map[string]bool{req.SourceSessionID: true}
	sess, items, targetIdx := directSess, directItems, directTargetIdx
	tier := req.Capability.Preferred

	fallbackOrErr := func(cause error) error {
		if !req.Capability.AllowPortableFallback {
			return cause
		}
		tier = ForkTierPortable
		resolvedSessionID = req.SourceSessionID
		usedAncestor = false
		return nil
	}

	for tier != ForkTierPortable && isInheritedItem(items, sess.ForkedThroughItemID, targetIdx) && sess.ForkedFromSessionID != "" {
		nextSessionID := sess.ForkedFromSessionID
		if visited[nextSessionID] {
			if err := fallbackOrErr(ErrNotFound); err != nil {
				return ForkResult{}, err
			}
			break
		}
		visited[nextSessionID] = true

		ancSess, ancState, ancItems, ancErr := loadForkSource(ctx, db, nextSessionID)
		if ancErr != nil {
			if !errors.Is(ancErr, ErrNotFound) {
				return ForkResult{}, ancErr
			}
			if err := fallbackOrErr(ancErr); err != nil {
				return ForkResult{}, err
			}
			break
		}
		if ancSess.ProviderKind != directSess.ProviderKind {
			if err := fallbackOrErr(ErrForkUnsupported); err != nil {
				return ForkResult{}, err
			}
			break
		}
		ancTargetIdx := findItemIndex(ancItems, resolvedItemID)
		if ancTargetIdx < 0 {
			if err := fallbackOrErr(ErrNotFound); err != nil {
				return ForkResult{}, err
			}
			break
		}
		if isItemInActiveTurn(ancItems[ancTargetIdx], ancState.ActiveTurnItemID) {
			if err := fallbackOrErr(ErrForkTurnActive); err != nil {
				return ForkResult{}, err
			}
			break
		}
		sess, items, targetIdx = ancSess, ancItems, ancTargetIdx
		resolvedSessionID = nextSessionID
		usedAncestor = true
	}

	isLatest := isLatestAssistantOrMessage(items, targetIdx)
	if tier == ForkTierCheckpoint {
		reachable := sess.ProviderSessionID != "" &&
			(req.Capability.NativeCheckpointReach == nil || req.Capability.NativeCheckpointReach(resolvedItemID))
		if !reachable {
			if err := fallbackOrErr(ErrForkUnsupported); err != nil {
				return ForkResult{}, err
			}
		}
	}
	if tier == ForkTierTip && (!isLatest || sess.ProviderSessionID == "") {
		failErr := ErrForkContextUnconfirmed
		if !isLatest {
			failErr = ErrForkTurnActive
		}
		if err := fallbackOrErr(failErr); err != nil {
			return ForkResult{}, err
		}
	}

	var providerSessionID string
	if tier != ForkTierPortable {
		if req.NativeForkCopy == nil {
			if err := fallbackOrErr(ErrForkUnsupported); err != nil {
				return ForkResult{}, err
			}
		} else if copiedID, copyErr := req.NativeForkCopy(ctx, resolvedSessionID, resolvedItemID, tier); copyErr != nil {
			if err := fallbackOrErr(copyErr); err != nil {
				return ForkResult{}, err
			}
		} else {
			providerSessionID = copiedID
		}
	}

	err = persistForkedSession(
		ctx, db, nowFn().UTC(), directSess, directState,
		req.NewSessionID, resolvedSessionID, resolvedItemID, providerSessionID, directRetained,
	)
	if err != nil {
		return ForkResult{}, err
	}
	return ForkResult{
		NewSessionID:      req.NewSessionID,
		ResolvedSourceID:  resolvedSessionID,
		ResolvedThroughID: resolvedItemID,
		Tier:              tier,
		ProviderSessionID: providerSessionID,
		CopiedItemCount:   len(directRetained),
		UsedAncestorChain: usedAncestor,
	}, nil
}

type SideChatCommand struct {
	Command  string
	Question string
}

func ParseSideChatDraft(draft string) (SideChatCommand, bool) {
	trimmed := strings.TrimSpace(draft)
	lower := strings.ToLower(trimmed)
	var cmd, rest string
	switch {
	case lower == "/btw" || strings.HasPrefix(lower, "/btw "):
		cmd = "btw"
		rest = strings.TrimSpace(trimmed[4:])
	case lower == "/side" || strings.HasPrefix(lower, "/side "):
		cmd = "side"
		rest = strings.TrimSpace(trimmed[5:])
	default:
		return SideChatCommand{}, false
	}
	return SideChatCommand{Command: cmd, Question: rest}, true
}

type SideChatDraftInput struct {
	Draft               string
	ImageCount          int
	PendingAttachments  int
	HasAttachmentRefs   bool
	HasPastedTextTokens bool
	HasAgentMentions    bool
}

// ValidateSideChatDraft enforces the plain-text-only invariant for /btw and /side drafts.
func ValidateSideChatDraft(in SideChatDraftInput) (SideChatCommand, error) {
	cmd, ok := ParseSideChatDraft(in.Draft)
	if !ok {
		return SideChatCommand{}, ErrInvalidArgument
	}
	if in.ImageCount > 0 || in.PendingAttachments > 0 ||
		in.HasAttachmentRefs || in.HasPastedTextTokens || in.HasAgentMentions {
		return SideChatCommand{}, ErrSideChatTextOnly
	}
	return cmd, nil
}

// SideChatPlan specifies how to open a /btw side chat without clearing the original draft
// until the side question is confirmed dispatched.
type SideChatPlan struct {
	ThroughItemID           string
	Question                string
	OpenInSplitRight        bool
	FocusSplitRight         bool
	ClearDraftOnlyAfterSent bool
}

// PrepareSideChat validates a plain-text /btw or /side draft and selects the latest finished
// assistant reply in sessionID's current epoch as the fork boundary.
func PrepareSideChat(
	ctx context.Context,
	db *sql.DB,
	sessionID string,
	draft SideChatDraftInput,
	sourceTabStillActive bool,
) (SideChatPlan, error) {
	cmd, err := ValidateSideChatDraft(draft)
	if err != nil {
		return SideChatPlan{}, err
	}
	_, state, items, err := loadForkSource(ctx, db, sessionID)
	if err != nil {
		return SideChatPlan{}, err
	}
	var latestFinishedID string
	hasRunningReply := false
	for i := len(items) - 1; i >= 0; i-- {
		it := items[i]
		if it.Kind != journal.ItemKindMessage || it.Role != "assistant" {
			continue
		}
		if isItemInActiveTurn(it, state.ActiveTurnItemID) {
			hasRunningReply = true
			continue
		}
		latestFinishedID = it.ItemID
		break
	}
	if latestFinishedID == "" {
		if hasRunningReply {
			return SideChatPlan{}, ErrSideChatReplyRunning
		}
		return SideChatPlan{}, ErrSideChatNoReply
	}
	return SideChatPlan{
		ThroughItemID:           latestFinishedID,
		Question:                cmd.Question,
		OpenInSplitRight:        sourceTabStillActive,
		FocusSplitRight:         sourceTabStillActive,
		ClearDraftOnlyAfterSent: true,
	}, nil
}

func loadForkSource(ctx context.Context, db *sql.DB, sessionID string) (journal.Session, journal.State, []journal.Item, error) {
	st, err := journal.NewStore(journal.StoreOptions{Writer: db})
	if err != nil {
		return journal.Session{}, journal.State{}, nil, err
	}
	sess, err := st.GetSession(ctx, sessionID)
	if err != nil {
		if errors.Is(err, journal.ErrNotFound) {
			return journal.Session{}, journal.State{}, nil, ErrNotFound
		}
		return journal.Session{}, journal.State{}, nil, err
	}
	state, err := st.GetState(ctx, sessionID)
	if err != nil {
		if errors.Is(err, journal.ErrNotFound) {
			return journal.Session{}, journal.State{}, nil, ErrNotFound
		}
		return journal.Session{}, journal.State{}, nil, err
	}
	rows, err := db.QueryContext(ctx, `
		SELECT session_id, epoch, item_id, ordinal, revision, sequence, COALESCE(turn_item_id, ''),
		       kind, role, COALESCE(producer_agent_id, ''), COALESCE(producer_parent_ref, ''),
		       lifecycle_state, payload_json, output_blob, created_at, updated_at
		FROM chat_items
		WHERE session_id = ? AND epoch = ?
		ORDER BY ordinal ASC`,
		sessionID, state.Epoch,
	)
	if err != nil {
		return journal.Session{}, journal.State{}, nil, err
	}
	defer rows.Close()
	var items []journal.Item
	hasTie := false
	for rows.Next() {
		var it journal.Item
		var kindRaw, createdRaw, updatedRaw string
		if err := rows.Scan(
			&it.SessionID, &it.Epoch, &it.ItemID, &it.Ordinal, &it.Revision, &it.Sequence,
			&it.TurnItemID, &kindRaw, &it.Role, &it.ProducerAgentID, &it.ProducerParentRef,
			&it.LifecycleState, &it.PayloadJSON, &it.OutputBlob, &createdRaw, &updatedRaw,
		); err != nil {
			return journal.Session{}, journal.State{}, nil, err
		}
		it.Kind = journal.ItemKind(kindRaw)
		it.CreatedAt = journal.ParseTime(createdRaw)
		it.UpdatedAt = journal.ParseTime(updatedRaw)
		if n := len(items); n > 0 && items[n-1].Ordinal == it.Ordinal {
			hasTie = true
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		return journal.Session{}, journal.State{}, nil, err
	}
	if hasTie {
		slices.SortFunc(items, func(a, b journal.Item) int {
			if a.Ordinal != b.Ordinal {
				if a.Ordinal < b.Ordinal {
					return -1
				}
				return 1
			}
			if a.Sequence != b.Sequence {
				if a.Sequence < b.Sequence {
					return -1
				}
				return 1
			}
			return strings.Compare(a.ItemID, b.ItemID)
		})
	}
	return sess, state, items, nil
}

func isItemInActiveTurn(it journal.Item, activeTurnID string) bool {
	return it.LifecycleState == "running" || (activeTurnID != "" && it.TurnItemID == activeTurnID)
}

func findItemIndex(items []journal.Item, itemID string) int {
	for i := range items {
		if items[i].ItemID == itemID {
			return i
		}
	}
	return -1
}

func isLatestAssistantOrMessage(items []journal.Item, idx int) bool {
	for i := len(items) - 1; i > idx; i-- {
		if items[i].Kind == journal.ItemKindMessage && items[i].Role == "assistant" {
			return false
		}
	}
	return true
}

func isInheritedItem(items []journal.Item, forkedThroughID string, idx int) bool {
	if forkedThroughID == "" {
		return false
	}
	boundary := findItemIndex(items, forkedThroughID)
	return boundary >= 0 && idx <= boundary
}

func persistForkedSession(
	ctx context.Context,
	db *sql.DB,
	now time.Time,
	src journal.Session,
	srcState journal.State,
	newSessionID, forkedFromID, forkedThroughID, providerSessionID string,
	retained []journal.Item,
) error {
	nowRaw := journal.FormatTime(now)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	var maxSeq int64
	for _, it := range retained {
		if it.Sequence > maxSeq {
			maxSeq = it.Sequence
		}
	}
	contextBoundary := srcState.ContextBoundary
	if contextBoundary > maxSeq {
		contextBoundary = maxSeq
	}
	if contextBoundary < 0 {
		contextBoundary = 0
	}
	var handoffJSON string
	if strings.TrimSpace(providerSessionID) == "" {
		hasRetainedHistory := false
		for _, it := range retained {
			if it.Sequence > contextBoundary && it.Kind != journal.ItemKindTurn {
				hasRetainedHistory = true
				break
			}
		}
		if hasRetainedHistory {
			var herr error
			handoffJSON, herr = EncodeContextCarryoverHandoff(src.ProviderKind, 0, 0)
			if herr != nil {
				return herr
			}
		}
	}

	envID := strings.TrimSpace(src.EnvID)
	if envID == "" {
		envID = "local"
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_sessions (
			id, workspace_id, env_id, workspace_dir, provider_kind, provider_session_id,
			adopted_native_id, account_home, runtime_fence, claim_status, owner_pid,
			owner_started_at, lease_expires_at, forked_from_session_id, forked_through_item_id,
			provider_handoff_json, title, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, '', ?, 0, 'idle', 0, 0, '', ?, ?, ?, ?, ?, ?)`,
		newSessionID, strings.TrimSpace(src.WorkspaceID), envID, src.WorkspaceDir, src.ProviderKind,
		providerSessionID, src.AccountHome, forkedFromID, forkedThroughID, handoffJSON, src.Title, nowRaw, nowRaw,
	); err != nil {
		return err
	}

	newEpoch := "ep-fork-1"
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO chat_state (
			session_id, epoch, last_sequence, retained_sequence, highest_fence,
			context_boundary, queue_revision, interaction_mode, permission_mode, last_activity_at
		) VALUES (?, ?, ?, 0, 0, ?, 0, ?, ?, ?)`,
		newSessionID, newEpoch, maxSeq, contextBoundary, srcState.InteractionMode, srcState.PermissionMode, nowRaw,
	); err != nil {
		return err
	}

	for _, it := range retained {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO chat_items (
				session_id, epoch, item_id, ordinal, revision, sequence, turn_item_id,
				kind, role, producer_agent_id, producer_parent_ref, lifecycle_state,
				payload_json, output_blob, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			newSessionID, newEpoch, it.ItemID, it.Ordinal, it.Revision, it.Sequence,
			journal.NullableText(it.TurnItemID), string(it.Kind), it.Role,
			journal.NullableText(it.ProducerAgentID), journal.NullableText(it.ProducerParentRef),
			it.LifecycleState, it.PayloadJSON, it.OutputBlob,
			journal.FormatTime(it.CreatedAt), journal.FormatTime(it.UpdatedAt),
		); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func extractPayloadText(payloadJSON string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(payloadJSON), &m); err != nil {
		return payloadJSON
	}
	for _, key := range []string{"text", "message", "output", "summary"} {
		if s, ok := m[key].(string); ok && strings.TrimSpace(s) != "" {
			return s
		}
	}
	return payloadJSON
}
