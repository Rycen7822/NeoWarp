package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

const maxPendingChatUIUpdates = 512

type pendingChatUIStore struct {
	mu     sync.Mutex
	bySess map[*chatui.SessionState][]func()
}

var pendingChatUI pendingChatUIStore

func (p *pendingChatUIStore) enqueue(sess *chatui.SessionState, fn func()) {
	if sess == nil || fn == nil {
		return
	}
	p.mu.Lock()
	if p.bySess == nil {
		p.bySess = make(map[*chatui.SessionState][]func())
	}
	q := p.bySess[sess]
	if len(q) >= maxPendingChatUIUpdates {
		q = append(q[1:], fn)
	} else {
		q = append(q, fn)
	}
	p.bySess[sess] = q
	p.mu.Unlock()
}

func (p *pendingChatUIStore) drain(sess *chatui.SessionState) []func() {
	if sess == nil {
		return nil
	}
	p.mu.Lock()
	q := p.bySess[sess]
	delete(p.bySess, sess)
	p.mu.Unlock()
	return q
}

func (p *pendingChatUIStore) drop(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	p.mu.Lock()
	delete(p.bySess, sess)
	p.mu.Unlock()
}

func (sh *Shell) flushPendingChatUI(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sh.closed.Load() {
		pendingChatUI.drop(sess)
		return
	}
	for _, fn := range pendingChatUI.drain(sess) {
		if sh.closed.Load() {
			return
		}
		fn()
	}
}

func (sh *Shell) flushAllPendingChatUI() {
	if sh.closed.Load() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	sh.wb.ade.ForEachChatSession(func(sess *chatui.SessionState) {
		sh.flushPendingChatUI(sess)
	})
}

func (sh *Shell) scheduleFlushPendingChatUI(sess *chatui.SessionState) {
	if sess == nil || sh.closed.Load() {
		return
	}
	if c := ui.Current(); c != nil {
		c.Post(func() { sh.flushPendingChatUI(sess) })
	}
}

func (sh *Shell) postChatUI(sess *chatui.SessionState, update func()) {
	if update == nil || sh.closed.Load() {
		return
	}
	wrapped := func() {
		if !sh.closed.Load() {
			update()
		}
	}
	if sess != nil && sess.Post(wrapped) {
		return
	}
	if sh.uiCtx.Post(wrapped) {
		return
	}
	if sess == nil {
		return
	}
	pendingChatUI.enqueue(sess, wrapped)
	flush := func() { sh.flushPendingChatUI(sess) }
	if sess.Post(flush) {
		return
	}
	sh.uiCtx.Post(flush)
}

func (sh *Shell) effectiveChatWorkspaceDir() string {
	if root := sh.activeWorkspaceRoot(); root != "" {
		return root
	}
	if d := resolveDataDir(sh.cfg.DataDir); d != "" {
		return d
	}
	if cwd, err := os.Getwd(); err == nil && strings.TrimSpace(cwd) != "" {
		return cwd
	}
	if home, err := os.UserHomeDir(); err == nil {
		return home
	}
	return "."
}

type wireSessionSnapshot struct {
	Session struct {
		ID           string `json:"id"`
		ProviderKind string `json:"provider_kind"`
		WorkspaceDir string `json:"workspace_dir"`
		Title        string `json:"title"`
	} `json:"session"`
	State struct {
		PermissionMode   string `json:"permission_mode"`
		InteractionMode  string `json:"interaction_mode"`
		ActiveTurnItemID string `json:"active_turn_item_id"`
		ContextUsageJSON string `json:"context_usage_json"`
		QueuePauseJSON   string `json:"queue_pause_json"`
		ThreadGoalJSON   string `json:"thread_goal_json"`
	} `json:"state"`
	Busy             bool            `json:"busy"`
	ActiveTurnItemID string          `json:"active_turn_item_id"`
	PermissionMode   string          `json:"permission_mode"`
	Model            string          `json:"model"`
	Effort           string          `json:"effort"`
	Fast             bool            `json:"fast"`
	PlanMode         bool            `json:"plan_mode"`
	ContextUsage     json.RawMessage `json:"context_usage"`
	PlanSteps        json.RawMessage `json:"plan_steps"`
	ThreadGoal       *wireThreadGoal `json:"thread_goal"`
	QueuePause       *wireQueuePause `json:"queue_pause"`
}

type wireThreadGoal struct {
	Text   string `json:"text"`
	Status string `json:"status"`
}

type wireQueuePause struct {
	Entries []struct {
		Reason string `json:"reason"`
		Detail string `json:"detail"`
	} `json:"entries"`
	Paused     bool   `json:"paused"`
	Reason     string `json:"reason"`
	UsageLimit bool   `json:"usage_limit"`
	Detail     string `json:"detail"`
}

func parseQueuePauseSnapshot(qp *wireQueuePause, rawJSON string) (chatui.QueuePauseState, bool) {
	src := qp
	if src == nil && strings.TrimSpace(rawJSON) != "" {
		var parsed wireQueuePause
		if json.Unmarshal([]byte(rawJSON), &parsed) == nil {
			src = &parsed
		}
	}
	if src == nil {
		return chatui.QueuePauseState{}, false
	}
	if len(src.Entries) > 0 {
		last := src.Entries[len(src.Entries)-1]
		reason := strings.TrimSpace(last.Reason)
		return chatui.QueuePauseState{
			Paused:     true,
			Reason:     reason,
			UsageLimit: strings.EqualFold(reason, "usage_limit") || strings.EqualFold(reason, "usage-limit"),
			Detail:     strings.TrimSpace(last.Detail),
		}, true
	}
	if src.Paused || strings.TrimSpace(src.Reason) != "" {
		return chatui.QueuePauseState{
			Paused:     src.Paused || strings.TrimSpace(src.Reason) != "",
			Reason:     strings.TrimSpace(src.Reason),
			UsageLimit: src.UsageLimit,
			Detail:     strings.TrimSpace(src.Detail),
		}, true
	}
	return chatui.QueuePauseState{}, true
}

func parsePermissionModeValue(raw string) (chatui.PermissionMode, bool) {
	switch chatui.PermissionMode(strings.ToLower(strings.TrimSpace(raw))) {
	case chatui.PermissionAsk:
		return chatui.PermissionAsk, true
	case chatui.PermissionAcceptEdits:
		return chatui.PermissionAcceptEdits, true
	case chatui.PermissionAuto:
		return chatui.PermissionAuto, true
	case chatui.PermissionFullAccess:
		return chatui.PermissionFullAccess, true
	case chatui.PermissionOwn:
		return chatui.PermissionOwn, true
	default:
		return "", false
	}
}

func (sh *Shell) subscribeChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)
	}()
}

func (sh *Shell) hydrateChatHistoryAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return
	}
	sh.postChatUI(sess, func() {
		sess.Hydrating.Set(true)
	})
	defer sh.postChatUI(sess, func() {
		sess.Hydrating.Set(false)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)

	var botRec *rpcv1.BotRecord
	if botID, _, isBot := sh.botForSessionID(sess.SessionID); isBot {
		var rec rpcv1.BotRecord
		if err := client.Call(ctx, rpcv1.MethodBotGet, rpcv1.BotIDParams{BotID: botID}, &rec); err == nil && rec.ID != "" {
			sh.cacheBotRecord(rec)
			botRec = &rec
			if strings.TrimSpace(rec.Folder) != "" {
				sh.setChatSessionBinding(sess.SessionID, tabWorkspaceBinding{WorkspaceDir: strings.TrimSpace(rec.Folder)})
			}
		}
	}

	var snap wireSessionSnapshot
	hasSnap := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sess.SessionID}, &snap) == nil

	var page chatHistoryPage
	hasPage := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
		"session_id": sess.SessionID,
		"limit":      defaultChatHistoryPageLimit,
	}, &page) == nil

	var batch mappedHistoryBatch
	if hasPage && len(page.Items) > 0 {
		batch = mapHistoryItemsToBatch(page.Items, true)
	}

	var pendingPrompt = batch.pendingPrompt
	var promptRes struct {
		Prompts []wirePendingPrompt `json:"prompts"`
	}
	if client.Call(ctx, rpcv1.MethodChatPromptList, map[string]any{"session_id": sess.SessionID}, &promptRes) == nil {
		for _, wp := range promptRes.Prompts {
			if strings.EqualFold(strings.TrimSpace(wp.Status), "pending") || strings.TrimSpace(wp.Status) == "" {
				raw, _ := json.Marshal(wp)
				if req, _ := parseWirePromptRequest(journal.WireItem{
					ItemID:         wp.PromptID,
					Kind:           journal.ItemKindApproval,
					LifecycleState: "pending",
					PayloadJSON:    string(raw),
				}); req != nil {
					pendingPrompt = req
					break
				}
			}
		}
	}

	cursor := ""
	if page.BeforeSequence > 0 {
		cursor = fmt.Sprintf("%d", page.BeforeSequence)
	}

	sh.postChatUI(sess, func() {
		if botRec != nil {
			if perm, ok := parsePermissionModeValue(botRec.PermissionMode); ok {
				sess.PermissionMode.Set(perm)
			}
			if eff := strings.TrimSpace(botRec.Effort); eff != "" && strings.TrimSpace(sess.Effort.Peek()) == "" {
				sess.Effort.Set(eff)
			}
			if ag := chatui.CanonicalAgentID(botRec.Agent); ag != "" && strings.TrimSpace(sess.AgentID.Peek()) == "" {
				sess.AgentID.Set(ag)
				sess.AgentLabel.Set(chatui.AgentDisplayName(ag))
			}
		}
		if hasSnap {
			if ag := chatui.CanonicalAgentID(snap.Session.ProviderKind); ag != "" {
				sess.AgentID.Set(ag)
				sess.AgentLabel.Set(chatui.AgentDisplayName(ag))
				if loaded := chatui.CanonicalAgentID(sess.ModelsAgent.Peek()); loaded != "" && loaded != ag {
					sess.Models.Set(nil)
					sess.ModelsAgent.Set("")
				}
			}
			permRaw := firstNonEmptyString(snap.PermissionMode, snap.State.PermissionMode)
			if perm, ok := parsePermissionModeValue(permRaw); ok {
				sess.PermissionMode.Set(perm)
			}
			if m := strings.TrimSpace(snap.Model); m != "" {
				sess.ModelID.Set(m)
				lbl := m
				for _, mc := range sess.Models.Peek() {
					if mc.ModelID == m && strings.TrimSpace(mc.ModelLabel) != "" {
						lbl = mc.ModelLabel
						break
					}
				}
				sess.ModelLabel.Set(lbl)
			}
			if eff := strings.TrimSpace(snap.Effort); eff != "" {
				sess.Effort.Set(eff)
			}
			sess.FastMode.Set(snap.Fast)
			planOn := snap.PlanMode || strings.EqualFold(strings.TrimSpace(snap.State.InteractionMode), "plan")
			sess.PlanMode.Set(planOn)
			sess.Busy.Set(snap.Busy || strings.TrimSpace(snap.ActiveTurnItemID) != "")
			usageRaw := strings.TrimSpace(string(snap.ContextUsage))
			if usageRaw == "" || usageRaw == "null" {
				usageRaw = snap.State.ContextUsageJSON
			}
			if u := parseWireContextUsage(usageRaw); u != nil {
				sess.ContextUsage.Set(u)
			}
			if steps, ok := parseWirePlanSteps(string(snap.PlanSteps)); ok {
				sess.PlanSteps.Set(steps)
			}
			goalText := ""
			if snap.ThreadGoal != nil {
				goalText = strings.TrimSpace(snap.ThreadGoal.Text)
			} else if strings.TrimSpace(snap.State.ThreadGoalJSON) != "" {
				var g wireThreadGoal
				if json.Unmarshal([]byte(snap.State.ThreadGoalJSON), &g) == nil {
					goalText = strings.TrimSpace(g.Text)
				}
			}
			if goalText != "" {
				sess.ThreadGoal.Set(goalText)
			}
			if qp, ok := parseQueuePauseSnapshot(snap.QueuePause, snap.State.QueuePauseJSON); ok {
				sess.QueuePause.Set(qp)
			}
		}
		if hasPage {
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			if len(batch.rows) > 0 {
				sess.PrependHistory(batch.rows, page.HasMoreBefore, cursor)
			} else {
				sess.HasOlderHistory.Set(page.HasMoreBefore)
				sess.OlderCursor.Set(cursor)
				sess.LoadingOlder.Set(false)
			}
			reconcileHistoryTurnSummaries(sess, batch.settledMeta)
			if sess.History != nil {
				for _, prompt := range batch.userPrompts {
					sess.History.Push(prompt)
				}
			}
		}
		if pendingPrompt != nil {
			sess.ActivePrompt.Set(pendingPrompt)
		}
	})

	sh.refreshChatQueueUI(ctx, client, sess)
}

func (sh *Shell) loadOlderChatHistoryAsync(sess *chatui.SessionState, cursor string, limit int) {
	if sess == nil {
		return
	}
	clearLoading := func() {
		sh.postChatUI(sess, func() {
			sess.LoadingOlder.Set(false)
		})
	}
	beforeSeq, err := strconv.ParseInt(strings.TrimSpace(cursor), 10, 64)
	if err != nil || beforeSeq <= 0 || sh.wb == nil || sh.wb.ade == nil {
		clearLoading()
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		clearLoading()
		return
	}
	if limit <= 0 {
		limit = 100
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		var page chatHistoryPage
		callErr := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
			"session_id":      sess.SessionID,
			"before_sequence": beforeSeq,
			"limit":           limit,
		}, &page)
		if callErr != nil {
			clearLoading()
			return
		}
		batch := mapHistoryItemsToBatch(page.Items, true)
		nextCursor := ""
		if page.BeforeSequence > 0 {
			nextCursor = fmt.Sprintf("%d", page.BeforeSequence)
		}
		sh.postChatUI(sess, func() {
			for _, tid := range batch.settledTurns {
				sess.SettledTurns.Add(tid)
			}
			sess.PrependHistory(batch.rows, page.HasMoreBefore, nextCursor)
			reconcileHistoryTurnSummaries(sess, batch.settledMeta)
		})
	}()
}

func (sh *Shell) jumpToOutlineAsync(sess *chatui.SessionState, entry chatui.OutlineEntry) {
	if sess == nil || strings.TrimSpace(entry.MessageID) == "" {
		return
	}
	if sess.Row(entry.MessageID) != nil {
		sess.RevealRow(entry.MessageID)
		return
	}
	if !sess.HasOlderHistory.Peek() || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return
	}
	startCursor := strings.TrimSpace(sess.OlderCursor.Peek())
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cursorStr := startCursor
		for pageNum := 0; pageNum < 10; pageNum++ {
			beforeSeq, err := strconv.ParseInt(cursorStr, 10, 64)
			if err != nil || beforeSeq <= 0 {
				break
			}
			var page chatHistoryPage
			if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
				"session_id":      sess.SessionID,
				"before_sequence": beforeSeq,
				"limit":           150,
			}, &page); err != nil {
				break
			}
			batch := mapHistoryItemsToBatch(page.Items, true)
			nextCursor := ""
			if page.BeforeSequence > 0 {
				nextCursor = fmt.Sprintf("%d", page.BeforeSequence)
			}
			found := false
			for _, r := range batch.rows {
				if r != nil && r.ID == entry.MessageID {
					found = true
					break
				}
			}
			doneCh := make(chan struct{})
			sh.postChatUI(sess, func() {
				for _, tid := range batch.settledTurns {
					sess.SettledTurns.Add(tid)
				}
				sess.PrependHistory(batch.rows, page.HasMoreBefore, nextCursor)
				if found {
					sess.RevealRow(entry.MessageID)
				}
				close(doneCh)
			})
			select {
			case <-doneCh:
			case <-ctx.Done():
				return
			}
			if found || !page.HasMoreBefore || nextCursor == "" || nextCursor == cursorStr {
				break
			}
			cursorStr = nextCursor
		}
	}()
}

func (sh *Shell) searchChatHistory(sess *chatui.SessionState, query, _ string) []chatui.FindMatch {
	q := strings.ToLower(strings.TrimSpace(query))
	if sess == nil || q == "" || !sess.HasOlderHistory.Peek() || sh.wb == nil || sh.wb.ade == nil {
		return nil
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return nil
	}
	cursorStr := strings.TrimSpace(sess.OlderCursor.Peek())
	if cursorStr == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	var pages [][]chatHistoryItem
	for pageNum := 0; pageNum < 5; pageNum++ {
		beforeSeq, err := strconv.ParseInt(cursorStr, 10, 64)
		if err != nil || beforeSeq <= 0 || ctx.Err() != nil {
			break
		}
		var page chatHistoryPage
		if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{
			"session_id":      sess.SessionID,
			"before_sequence": beforeSeq,
			"limit":           defaultChatHistoryPageLimit,
		}, &page); err != nil || len(page.Items) == 0 {
			break
		}
		pages = append(pages, page.Items)
		if !page.HasMoreBefore || page.BeforeSequence <= 0 {
			break
		}
		next := fmt.Sprintf("%d", page.BeforeSequence)
		if next == cursorStr {
			break
		}
		cursorStr = next
	}

	var hits []chatui.FindMatch
	for pi := len(pages) - 1; pi >= 0; pi-- {
		batch := mapHistoryItemsToBatch(pages[pi], false)
		for _, row := range batch.rows {
			if row == nil {
				continue
			}
			hits = append(hits, chatui.ScanRowMatches(row, q)...)
		}
	}
	return hits
}

func (sh *Shell) resetChatComposerForSend(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
	sess.Busy.Set(true)
	sess.ActivityLine.Set(sh.T(i18n.KeyShellSending))
	if sess.FollowingEnd != nil {
		sess.FollowingEnd.Set(true)
	}
	sess.ScrollToEnd()
}

func (sh *Shell) clearChatComposerDraftOnly(sess *chatui.SessionState) {
	if sess == nil {
		return
	}
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
}

func (sh *Shell) effectiveChatAgent(sess *chatui.SessionState) string {
	raw := firstNonEmptyString(sess.AgentID.Peek(), sh.Settings().EffectiveChatDefaultAgent(), "codex")
	if canon := chatui.CanonicalAgentID(raw); canon != "" {
		return canon
	}
	return "codex"
}

func formatDispatchedPromptText(text string, reply *chatui.ReplyTarget, quote *chatui.SelectionQuote) string {
	var parts []string
	if reply != nil {
		excerpt := strings.TrimSpace(reply.Excerpt)
		if excerpt != "" {
			who := strings.TrimSpace(reply.AgentLabel)
			if who == "" {
				if reply.Author == chatui.RoleUser {
					who = "user"
				} else {
					who = "assistant"
				}
			}
			lines := strings.Split(excerpt, "\n")
			quoted := make([]string, 0, len(lines)+1)
			quoted = append(quoted, fmt.Sprintf("> Replying to %s:", who))
			for _, ln := range lines {
				quoted = append(quoted, "> "+ln)
			}
			parts = append(parts, strings.Join(quoted, "\n"))
		}
	}
	if quote != nil && strings.TrimSpace(quote.Text) != "" {
		header := ""
		if src := strings.TrimSpace(quote.SourcePath); src != "" {
			if quote.LineStart > 0 && quote.LineEnd >= quote.LineStart {
				header = fmt.Sprintf("`%s:L%d-L%d`\n", src, quote.LineStart, quote.LineEnd)
			} else if quote.LineStart > 0 {
				header = fmt.Sprintf("`%s:L%d`\n", src, quote.LineStart)
			} else {
				header = fmt.Sprintf("`%s`\n", src)
			}
		}
		parts = append(parts, header+"```\n"+strings.TrimRight(quote.Text, "\n")+"\n```")
	}
	if trimmed := strings.TrimSpace(text); trimmed != "" {
		parts = append(parts, trimmed)
	}
	return strings.Join(parts, "\n\n")
}

func (sh *Shell) handleLocalSlashCommand(sess *chatui.SessionState, payload chatui.SendPayload) (bool, chatui.SendPayload) {
	if sess == nil || len(payload.Attachments) > 0 {
		return false, payload
	}
	trimmed := strings.TrimSpace(payload.Text)
	if !strings.HasPrefix(trimmed, "/") {
		return false, payload
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false, payload
	}
	cmd := strings.ToLower(fields[0])
	rest := strings.TrimSpace(strings.TrimPrefix(trimmed, fields[0]))
	switch cmd {
	case "/plan":
		if rest == "" || strings.EqualFold(rest, "on") || strings.EqualFold(rest, "off") {
			next := !sess.PlanMode.Peek()
			if strings.EqualFold(rest, "on") {
				next = true
			} else if strings.EqualFold(rest, "off") {
				next = false
			}
			prev := sess.PlanMode.Peek()
			sess.PlanMode.Set(next)
			sh.clearChatComposerDraftOnly(sess)
			sh.updateChatSessionOptionsAsync(sess, map[string]any{"plan_mode": next}, func() {
				sess.PlanMode.Set(prev)
			})
			return true, payload
		}
		prev := sess.PlanMode.Peek()
		sess.PlanMode.Set(true)
		sh.updateChatSessionOptionsAsync(sess, map[string]any{"plan_mode": true}, func() {
			sess.PlanMode.Set(prev)
		})
		payload.Text = rest
		payload.PlanMode = true
		return false, payload
	case "/model":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			sess.ClosePopovers()
			if sess.ModelPickerOpen != nil {
				sess.ModelPickerOpen.Set(true)
			}
			if len(sess.Models.Peek()) == 0 && !sess.ModelsLoading.Peek() {
				sh.fetchChatModelsAsync(sess, sess.AgentID.Peek(), false, true)
			}
			return true, payload
		}
		return false, payload
	case "/new":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			if botID, _, isBot := sh.botForSessionID(sess.SessionID); isBot {
				newChatID := fmt.Sprintf("s-%x", time.Now().UnixNano()&0xffffffff)
				sh.OpenBotChatTab(botID, newChatID, "", true)
			} else {
				sh.OpenChatTab("")
			}
			return true, payload
		}
		return false, payload
	case "/clear":
		if rest == "" {
			sh.clearChatComposerDraftOnly(sess)
			sess.ContextUsage.Set(nil)
			notice := chatui.NewMessageRow("", "", chatui.RoleSystem, "", false)
			notice.NoticeKind = "cleared"
			sess.AppendRow(notice)
			return true, payload
		}
		return false, payload
	default:
		return false, payload
	}
}

func (sh *Shell) sendChatPayload(sess *chatui.SessionState, payload chatui.SendPayload) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	if handled, updated := sh.handleLocalSlashCommand(sess, payload); handled {
		return
	} else {
		payload = updated
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" && len(payload.Attachments) == 0 {
		return
	}
	dispatchedText := formatDispatchedPromptText(text, payload.Reply, payload.Quote)
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	optimisticAppended := false

	if payload.Mode == chatui.DeliveryQueue {
		sh.clearChatComposerDraftOnly(sess)
	} else {
		displayText := text
		if displayText == "" {
			displayText = sh.formatAttachmentSummary(payload.Attachments)
		}
		userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, displayText, false)
		if len(payload.Attachments) > 0 {
			userRow.Attachments = slices.Clone(payload.Attachments)
		}
		if payload.Reply != nil {
			copied := *payload.Reply
			userRow.Reply = &copied
		}
		sess.AppendRow(userRow)
		optimisticAppended = true
		sh.resetChatComposerForSend(sess)
	}

	go sh.dispatchChatPayloadAsync(sess, msgID, optimisticAppended, dispatchedText, payload)
}

func (sh *Shell) formatAttachmentSummary(atts []chatui.Attachment) string {
	names := make([]string, 0, len(atts))
	for _, att := range atts {
		name := strings.TrimSpace(att.Name)
		if name == "" {
			name = strings.TrimSpace(filepath.Base(att.Path))
		}
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return sh.T(i18n.KeyShellAttachment)
	}
	return sh.Tf(i18n.KeyShellAttachedS, strings.Join(names, ", "))
}

func (sh *Shell) dispatchChatPayloadAsync(
	sess *chatui.SessionState,
	msgID string,
	optimisticAppended bool,
	text string,
	payload chatui.SendPayload,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellDaemonUnavailable)+err.Error())
		return
	}

	provider := sh.effectiveChatAgent(sess)
	binding, _ := sh.chatSessionBinding(sess.SessionID)
	wsRoot := sh.chatSessionWorkspaceDir(sess)

	if err := ensureRemoteChatSession(
		ctx, client, sess.SessionID, wsRoot, binding.WorkspaceID, binding.EnvID, provider, sess.Title.Peek(),
	); err != nil {
		sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellCreateChatSessionFailed)+err.Error())
		return
	}
	_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)
	if binding.WorkspaceID != "" {
		sh.scheduleProjectsCatalogRefresh()
	}
	sh.maybeAutoTitleBotSession(ctx, client, sess.SessionID, strings.TrimSpace(payload.Text))

	var uploaded []rpcv1.ChatAttachmentRef
	if len(payload.Attachments) > 0 {
		uploaded = make([]rpcv1.ChatAttachmentRef, 0, len(payload.Attachments))
		for _, att := range payload.Attachments {
			uploadParams := rpcv1.ChatAttachmentUploadParams{
				SessionID:  sess.SessionID,
				Name:       strings.TrimSpace(att.Name),
				SourcePath: strings.TrimSpace(att.Path),
			}
			var upRes rpcv1.ChatAttachmentUploadResult
			err := client.Call(ctx, rpcv1.MethodChatAttachmentUpload, uploadParams, &upRes)
			if err != nil {
				var rpcErr *rpcv1.Error
				if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeMethodNotFound {
					uploaded = append(uploaded, rpcv1.ChatAttachmentRef{
						ID:        att.ID,
						Name:      att.Name,
						Path:      att.Path,
						MimeType:  att.MimeType,
						SizeBytes: att.SizeBytes,
					})
					continue
				}
				sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellAttachmentUploadFailed)+err.Error())
				return
			}
			ref := upRes.Attachment
			if strings.TrimSpace(ref.Path) == "" {
				ref.Path = att.Path
			}
			if strings.TrimSpace(ref.Name) == "" {
				ref.Name = att.Name
			}
			uploaded = append(uploaded, ref)
		}
	}

	method := rpcv1.MethodChatSessionSend
	mode := "queue"
	if payload.Mode == chatui.DeliverySteer {
		method = rpcv1.MethodChatSessionSteer
		mode = "steer"
	}
	sendParams := map[string]any{
		"session_id":      sess.SessionID,
		"message_id":      msgID,
		"text":            text,
		"mode":            mode,
		"permission_mode": string(payload.PermissionMode),
		"model":           strings.TrimSpace(payload.ModelID),
		"effort":          strings.TrimSpace(payload.Effort),
		"fast":            payload.FastMode,
		"plan_mode":       payload.PlanMode,
	}
	if payload.Mode == chatui.DeliverySteer {
		sendParams["child_ready"] = true
	}
	if len(uploaded) > 0 {
		sendParams["attachments"] = uploaded
	}
	var sendRes struct {
		Admission struct {
			Outcome string `json:"outcome"`
		} `json:"admission"`
		TurnRunning bool `json:"turn_running"`
	}
	if err := client.Call(ctx, method, sendParams, &sendRes); err != nil {
		sh.failChatSendWithRestore(sess, msgID, optimisticAppended, payload, sh.T(i18n.KeyShellSendFailed)+err.Error())
		return
	}
	if sendRes.Admission.Outcome == "queued" {
		turnRunning := sendRes.TurnRunning
		sh.postChatUI(sess, func() {
			if optimisticAppended {
				removeTrailingRowIfID(sess, msgID)
			}
			sess.Busy.Set(turnRunning)
			if !turnRunning {
				sess.ActivityLine.Set("")
			}
		})
		sh.refreshChatQueueUI(ctx, client, sess)
	}
}

func removeTrailingRowIfID(sess *chatui.SessionState, msgID string) {
	if sess == nil || msgID == "" {
		return
	}
	rows := sess.Rows.Peek()
	if len(rows) > 0 && rows[len(rows)-1] != nil && rows[len(rows)-1].ID == msgID {
		sess.RemoveRowsAfter(msgID, true)
	}
}

func ensureRemoteChatSession(
	ctx context.Context,
	client *ipc.Client,
	sessionID, wsRoot, workspaceID, envID, provider, title string,
) error {
	err := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sessionID}, nil)
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code != rpcv1.CodeNotFound {
		return err
	}
	params := map[string]any{
		"id":            sessionID,
		"workspace_dir": wsRoot,
		"provider_kind": provider,
		"title":         title,
	}
	if cleanWS := strings.TrimSpace(workspaceID); cleanWS != "" {
		params["workspace_id"] = cleanWS
	}
	if cleanEnv := strings.TrimSpace(envID); cleanEnv != "" {
		params["env_id"] = cleanEnv
		if distro, ok := strings.CutPrefix(cleanEnv, "wsl:"); ok && strings.TrimSpace(distro) != "" {
			params["wsl_distro"] = strings.TrimSpace(distro)
		}
	}
	err = client.Call(ctx, rpcv1.MethodChatSessionCreate, params, nil)
	if err != nil {
		var cerr *rpcv1.Error
		if errors.As(err, &cerr) && cerr.Code == rpcv1.CodeOperationConflict {
			return nil
		}
		return err
	}
	return nil
}

func (sh *Shell) failChatSendUI(sess *chatui.SessionState, msg string) {
	sh.postChatUI(sess, func() {
		sess.Busy.Set(false)
		sess.ActivityLine.Set("")
		sess.Notice.Set(msg)
	})
}

func (sh *Shell) failChatSendWithRestore(
	sess *chatui.SessionState,
	msgID string,
	optimisticAppended bool,
	payload chatui.SendPayload,
	msg string,
) {
	sh.postChatUI(sess, func() {
		if optimisticAppended {
			removeTrailingRowIfID(sess, msgID)
		}
		if sess.Draft != nil && strings.TrimSpace(sess.Draft.String()) == "" && payload.Text != "" {
			sess.Draft.Set(payload.Text)
		}
		if len(sess.Attachments.Peek()) == 0 && len(payload.Attachments) > 0 {
			sess.Attachments.Set(slices.Clone(payload.Attachments))
		}
		if sess.ReplyTarget.Peek() == nil && payload.Reply != nil {
			copied := *payload.Reply
			sess.SetReplyTarget(&copied)
		}
		if sess.SelectionQuote.Peek() == nil && payload.Quote != nil {
			copied := *payload.Quote
			sess.SetSelectionQuote(&copied)
		}
		sess.Busy.Set(false)
		sess.ActivityLine.Set("")
		sess.Notice.Set(msg)
	})
}

func (sh *Shell) updateChatSessionOptionsAsync(
	sess *chatui.SessionState,
	fields map[string]any,
	rollback func(),
) {
	if sess == nil || len(fields) == 0 || sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		return
	}
	params := make(map[string]any, len(fields)+1)
	for k, v := range fields {
		params[k] = v
	}
	params["session_id"] = sess.SessionID
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err := client.Call(ctx, rpcv1.MethodChatSessionUpdate, params, nil)
		if err == nil {
			return
		}
		var rpcErr *rpcv1.Error
		if errors.As(err, &rpcErr) && (rpcErr.Code == rpcv1.CodeNotFound || rpcErr.Code == rpcv1.CodeMethodNotFound) {
			return
		}
		sh.postChatUI(sess, func() {
			if rollback != nil {
				rollback()
			}
			sess.Notice.Set(sh.T(i18n.KeyShellSaveFailed) + err.Error())
		})
	}()
}

func (sh *Shell) steerQueuedChatAsync(sess *chatui.SessionState, messageID string) {
	cleanID := strings.TrimSpace(messageID)
	if sess == nil || cleanID == "" {
		return
	}
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		return client.Call(ctx, rpcv1.MethodChatQueueSteer, map[string]any{
			"session_id":  sess.SessionID,
			"message_id":  cleanID,
			"child_ready": true,
		}, nil)
	})
}

func (sh *Shell) stopChatWorkerAsync(sess *chatui.SessionState, workerID string) {
	cleanID := strings.TrimSpace(workerID)
	if sess == nil || cleanID == "" {
		return
	}
	workers := slices.Clone(sess.Workers.Peek())
	for i := range workers {
		if workers[i].ID == cleanID {
			workers[i].Status = "stopped"
			break
		}
	}
	sess.Workers.Set(workers)
	if sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		return
	}
	botID := sh.botIDForSession(sess)
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		params := map[string]any{"worker_id": cleanID}
		if botID != "" {
			params["bot_id"] = botID
		}
		_ = client.Call(ctx, rpcv1.MethodBotOrchWorkerStop, params, nil)
	}()
}

func (sh *Shell) refreshChatQueueUI(ctx context.Context, client *ipc.Client, sess *chatui.SessionState) {
	var qRes struct {
		QueueRevision string `json:"queue_revision"`
		Cards         []struct {
			MessageID    string `json:"message_id"`
			State        string `json:"state"`
			DeliveryMode string `json:"delivery_mode"`
			HoldReason   string `json:"hold_reason"`
			TargetAgent  string `json:"target_agent"`
			PayloadJSON  string `json:"payload_json"`
		} `json:"cards"`
	}
	if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes); err != nil {
		return
	}
	items := make([]chatui.QueuedMessage, 0, len(qRes.Cards))
	for _, c := range qRes.Cards {
		items = append(items, chatui.QueuedMessage{
			ID:           c.MessageID,
			Text:         extractJSONTextField(c.PayloadJSON),
			TargetAgent:  c.TargetAgent,
			DeliveryMode: chatui.DeliveryMode(c.DeliveryMode),
			State:        c.State,
			HoldReason:   c.HoldReason,
		})
	}
	rev := strings.TrimSpace(qRes.QueueRevision)
	sh.postChatUI(sess, func() {
		sess.Queue.Set(items)
		if sess.QueueRevision != nil {
			sess.QueueRevision.Set(rev)
		}
	})
}

func (sh *Shell) runChatQueueRPC(sess *chatui.SessionState, fn func(context.Context, *ipc.Client) error) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err == nil {
			err = fn(ctx, client)
		}
		if err != nil {
			sh.failChatSendUI(sess, sh.T(i18n.KeyShellQueueActionFailed)+err.Error())
			return
		}
		sh.refreshChatQueueUI(ctx, client, sess)
	}()
}

func (sh *Shell) sendAllQueuedChatAsync(sess *chatui.SessionState) {
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		rev := ""
		if sess.QueueRevision != nil {
			rev = strings.TrimSpace(sess.QueueRevision.Peek())
		}
		if rev == "" {
			var qRes struct {
				QueueRevision string `json:"queue_revision"`
			}
			if err := client.Call(ctx, rpcv1.MethodChatQueueList, map[string]any{"session_id": sess.SessionID}, &qRes); err != nil {
				return err
			}
			rev = strings.TrimSpace(qRes.QueueRevision)
		}
		return client.Call(ctx, rpcv1.MethodChatQueueSendAll, map[string]any{
			"session_id":        sess.SessionID,
			"expected_revision": rev,
		}, nil)
	})
}

func (sh *Shell) stopChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	settleChatSessionStreamingRows(sess, true)
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.Call(ctx, rpcv1.MethodChatSessionStop, map[string]any{"session_id": sess.SessionID}, nil)
	}()
}

func (sh *Shell) chatQueueActionAsync(sess *chatui.SessionState, method string, params map[string]any) {
	sh.runChatQueueRPC(sess, func(ctx context.Context, client *ipc.Client) error {
		return client.Call(ctx, method, params, nil)
	})
}

func (sh *Shell) rewindChatSessionAsync(sess *chatui.SessionState, messageID string) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil || strings.TrimSpace(messageID) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		if err := client.Call(ctx, rpcv1.MethodChatSessionRewind, map[string]any{
			"session_id": sess.SessionID,
			"item_id":    messageID,
		}, nil); err != nil {
			sh.failChatSendUI(sess, sh.T(i18n.KeyShellRewindFailed)+err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			sess.RemoveRowsAfter(messageID, false)
		})
	}()
}

func (sh *Shell) fetchChatModelsAsync(sess *chatui.SessionState, agentID string, force, ensureDaemon bool) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	agent := chatui.CanonicalAgentID(agentID)
	if agent == "" {
		agent = chatui.CanonicalAgentID(sh.effectiveChatAgent(sess))
	}
	if !ensureDaemon && !sh.wb.ade.DaemonConnected() {
		return
	}
	sh.postChatUI(sess, func() {
		if sess.ModelsAgent.Peek() != agent {
			sess.Models.Set(nil)
		}
		sess.ModelsAgent.Set(agent)
		sess.ModelsLoading.Set(true)
		sess.ModelsError.Set("")
	})

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
		defer cancel()

		var client *ipc.Client
		var err error
		if ensureDaemon {
			client, err = sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		} else {
			client = sh.wb.ade.DaemonClient()
			if client == nil {
				err = errors.New("daemon not connected")
			}
		}
		if err != nil {
			sh.postChatUI(sess, func() {
				if sess.ModelsAgent.Peek() != agent {
					return
				}
				sess.ModelsLoading.Set(false)
				sess.ModelsError.Set(sh.T(i18n.KeyShellDaemonUnavailable) + err.Error())
			})
			return
		}

		params := map[string]any{
			"scope_key":  agent,
			"agent_kind": agent,
		}
		if binding, ok := sh.chatSessionBinding(sess.SessionID); ok {
			if cleanEnv := strings.TrimSpace(binding.EnvID); cleanEnv != "" {
				params["env_id"] = cleanEnv
				if distro, ok := strings.CutPrefix(cleanEnv, "wsl:"); ok && strings.TrimSpace(distro) != "" {
					params["wsl_distro"] = strings.TrimSpace(distro)
				}
			}
			if cleanWS := strings.TrimSpace(binding.WorkspaceID); cleanWS != "" {
				params["workspace_id"] = cleanWS
			}
		}
		if force {
			params["input_stamp"] = fmt.Sprintf("refresh-%d", time.Now().UnixNano())
		}
		var entry catalog.Entry
		callErr := client.Call(ctx, rpcv1.MethodChatModelsList, params, &entry)
		sh.postChatUI(sess, func() {
			if sess.ModelsAgent.Peek() != agent {
				return
			}
			sess.ModelsLoading.Set(false)
			if callErr != nil {
				sess.ModelsError.Set(callErr.Error())
				return
			}
			choices := make([]chatui.ModelChoice, 0, len(entry.Models))
			agentLbl := chatui.AgentDisplayName(agent)
			for _, m := range entry.Models {
				if strings.TrimSpace(m.ID) == "" {
					continue
				}
				disp := strings.TrimSpace(m.DisplayName)
				if disp == "" {
					disp = m.ID
				}
				choices = append(choices, chatui.ModelChoice{
					AgentID:       agent,
					AgentLabel:    agentLbl,
					ModelID:       m.ID,
					ModelLabel:    disp,
					Efforts:       append([]string(nil), m.Efforts...),
					DefaultEffort: m.DefaultEffort,
					SupportsFast:  m.SupportsFast,
				})
			}
			sess.Models.Set(choices)
			if len(choices) == 0 {
				reason := firstNonEmptyString(entry.ErrorDetail, entry.UnavailableReason)
				if reason == "" {
					reason = sh.Tf(i18n.KeyShellNoModelsReturnedByS, agentLbl)
				}
				sess.ModelsError.Set(reason)
				return
			}
			sess.ModelsError.Set("")
			matched := findModelChoice(choices, sess.ModelID.Peek())
			if matched == nil {
				matched = findModelChoice(choices, entry.DefaultModel)
			}
			if matched != nil {
				sess.ModelID.Set(matched.ModelID)
				sess.ModelLabel.Set(matched.ModelLabel)
				if strings.TrimSpace(sess.Effort.Peek()) == "" && matched.DefaultEffort != "" {
					sess.Effort.Set(matched.DefaultEffort)
				}
			}
		})
	}()
}

func findModelChoice(choices []chatui.ModelChoice, id string) *chatui.ModelChoice {
	needle := strings.TrimSpace(id)
	if needle == "" {
		return nil
	}
	for i := range choices {
		if choices[i].ModelID == needle {
			return &choices[i]
		}
	}
	return nil
}

func (sh *Shell) syncChatSessionAgentAsync(
	sess *chatui.SessionState,
	prevAgent, prevModel, prevModelLabel, targetAgent, targetModel string,
) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil || !sh.wb.ade.DaemonConnected() {
		return
	}
	permMode := string(sess.PermissionMode.Peek())
	targetAgent = chatui.CanonicalAgentID(targetAgent)
	prevAgent = chatui.CanonicalAgentID(prevAgent)
	go func() {
		client := sh.wb.ade.DaemonClient()
		if client == nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		params := map[string]any{
			"session_id":      sess.SessionID,
			"target_agent":    targetAgent,
			"target_model":    targetModel,
			"permission_mode": permMode,
		}
		var res map[string]any
		err := client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
				return
			}
			msg := sh.T(i18n.KeyShellCouldNotSwitchAgent) + err.Error()
			if strings.Contains(err.Error(), "lacks approval support") {
				agName := chatui.AgentDisplayName(targetAgent)
				msg = sh.Tf(i18n.KeyShellCannotSwitchAnAskMode, agName, agName)
			}
			sh.postChatUI(sess, func() {
				if prevAgent != "" && strings.EqualFold(strings.TrimSpace(sess.AgentID.Peek()), targetAgent) {
					sess.AgentID.Set(prevAgent)
					sess.AgentLabel.Set(chatui.AgentDisplayName(prevAgent))
					sess.ModelID.Set(prevModel)
					sess.ModelLabel.Set(firstNonEmptyString(prevModelLabel, "Default"))
					sh.fetchChatModelsAsync(sess, prevAgent, false, false)
				}
				sess.Notice.Set(msg)
			})
		}
	}()
}
