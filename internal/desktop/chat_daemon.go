package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (sh *Shell) effectiveDataDir() string {
	return resolveDataDir(sh.cfg.DataDir)
}

func (sh *Shell) postChatUI(sess *chatui.SessionState, update func()) {
	if !sess.Post(update) {
		sh.postUI(update)
	}
}

func (sh *Shell) effectiveChatWorkspaceDir() string {
	if root := sh.activeWorkspaceRoot(); root != "" {
		return root
	}
	if d := sh.effectiveDataDir(); d != "" {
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

func (sh *Shell) hydrateChatHistoryAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	client := sh.wb.ade.DaemonClient()
	if client == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var page chatHistoryPage
	if err := client.Call(ctx, rpcv1.MethodChatHistoryPage, map[string]any{"session_id": sess.SessionID}, &page); err != nil {
		return
	}
	if len(page.Items) == 0 {
		return
	}
	rows := make([]*chatui.MessageRow, 0, len(page.Items))
	for _, it := range page.Items {
		row := chatui.NewMessageRow(
			it.ItemID, it.TurnItemID, chatRoleFromWire(it.Kind, it.Role), extractJSONTextField(it.PayloadJSON), false,
		)
		if it.LifecycleState == "failed" {
			row.ReportsFailure = true
		}
		rows = append(rows, row)
	}
	cursor := ""
	if page.BeforeSequence > 0 {
		cursor = fmt.Sprintf("%d", page.BeforeSequence)
	}
	sh.postChatUI(sess, func() {
		sess.PrependHistory(rows, page.HasMoreBefore, cursor)
	})
}

func (sh *Shell) sendChatPayload(sess *chatui.SessionState, payload chatui.SendPayload) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	text := strings.TrimSpace(payload.Text)
	if text == "" && len(payload.Attachments) == 0 {
		return
	}
	displayText := text
	if displayText == "" {
		displayText = formatAttachmentSummary(payload.Attachments)
	}
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, displayText, false)
	sess.AppendRow(userRow)
	if sess.Draft != nil {
		sess.Draft.Set("")
	}
	sess.ClearAttachments()
	sess.ClearReplyTarget()
	sess.ClearSelectionQuote()
	sess.Notice.Set("")
	sess.Busy.Set(true)
	sess.ActivityLine.Set("Sending…")
	sess.ScrollToEnd()

	go sh.dispatchChatPayloadAsync(sess, msgID, text, payload)
}

func formatAttachmentSummary(atts []chatui.Attachment) string {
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
		return "[Attachment]"
	}
	return "[Attached: " + strings.Join(names, ", ") + "]"
}

func (sh *Shell) dispatchChatPayloadAsync(
	sess *chatui.SessionState,
	msgID, text string,
	payload chatui.SendPayload,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		sh.failChatSendUI(sess, "Daemon unavailable: "+err.Error())
		return
	}

	provider := strings.TrimSpace(sess.AgentID.Peek())
	if provider == "" {
		provider = sh.Settings().EffectiveChatDefaultAgent()
	}
	if provider == "" {
		provider = "codex"
	}
	wsRoot := sh.effectiveChatWorkspaceDir()

	if err := ensureRemoteChatSession(ctx, client, sess.SessionID, wsRoot, provider, sess.Title.Peek()); err != nil {
		sh.failChatSendUI(sess, "Create chat session failed: "+err.Error())
		return
	}
	_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)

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
				sh.failChatSendUI(sess, "Attachment upload failed: "+err.Error())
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
	if len(uploaded) > 0 {
		sendParams["attachments"] = uploaded
	}
	var sendRes struct {
		Admission struct {
			Outcome string `json:"outcome"`
		} `json:"admission"`
	}
	if err := client.Call(ctx, method, sendParams, &sendRes); err != nil {
		sh.failChatSendUI(sess, "Send failed: "+err.Error())
		return
	}
	if sendRes.Admission.Outcome == "queued" {
		sh.refreshChatQueueUI(ctx, client, sess)
	}
}

func (sh *Shell) handoffChatSessionAsync(sess *chatui.SessionState) {
	if sess == nil || sh.wb == nil || sh.wb.ade == nil {
		return
	}
	curAgent := strings.TrimSpace(sess.AgentID.Peek())
	if curAgent == "" {
		curAgent = sh.Settings().EffectiveChatDefaultAgent()
	}
	if curAgent == "" {
		curAgent = "codex"
	}
	targetAgent, targetModel := nextHandoffTarget(sess, curAgent)
	permMode := string(sess.PermissionMode.Peek())
	wsRoot := sh.effectiveChatWorkspaceDir()
	title := sess.Title.Peek()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err != nil {
			sh.postChatUI(sess, func() {
				sess.Notice.Set("Handoff failed: " + err.Error())
			})
			return
		}
		params := map[string]any{
			"session_id":      sess.SessionID,
			"target_agent":    targetAgent,
			"target_model":    targetModel,
			"permission_mode": permMode,
		}
		var res struct {
			FromAgent   string `json:"from_agent"`
			TargetAgent string `json:"target_agent"`
		}
		err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
		if err != nil {
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
				if ensureErr := ensureRemoteChatSession(ctx, client, sess.SessionID, wsRoot, curAgent, title); ensureErr == nil {
					err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
				}
			}
		}
		if err != nil {
			sh.postChatUI(sess, func() {
				sess.Notice.Set("Handoff failed: " + err.Error())
			})
			return
		}
		nextAgent := strings.TrimSpace(res.TargetAgent)
		if nextAgent == "" {
			nextAgent = targetAgent
		}
		sh.postChatUI(sess, func() {
			sess.AgentID.Set(nextAgent)
			sess.AgentLabel.Set(nextAgent)
			if targetModel != "" {
				sess.ModelID.Set(targetModel)
				sess.ModelLabel.Set(targetModel)
			}
			sess.Notice.Set(fmt.Sprintf("Handed off to %s", nextAgent))
		})
	}()
}

func nextHandoffTarget(sess *chatui.SessionState, curAgent string) (string, string) {
	if sess != nil && sess.Models != nil {
		for _, m := range sess.Models.Peek() {
			ag := strings.TrimSpace(m.AgentID)
			if ag != "" && !strings.EqualFold(ag, curAgent) {
				return ag, strings.TrimSpace(m.ModelID)
			}
		}
	}
	candidates := []string{"codex", "claude", "pi", "agy", "agui"}
	for idx, c := range candidates {
		if strings.EqualFold(c, curAgent) {
			return candidates[(idx+1)%len(candidates)], ""
		}
	}
	return "claude", ""
}

func ensureRemoteChatSession(ctx context.Context, client *ipc.Client, sessionID, wsRoot, provider, title string) error {
	err := client.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": sessionID}, nil)
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) && rpcErr.Code != rpcv1.CodeNotFound {
		return err
	}
	err = client.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
		"id":            sessionID,
		"workspace_dir": wsRoot,
		"provider_kind": provider,
		"title":         title,
	}, nil)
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

func (sh *Shell) refreshChatQueueUI(ctx context.Context, client *ipc.Client, sess *chatui.SessionState) string {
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
		return ""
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
	return rev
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
			sh.failChatSendUI(sess, "Queue action failed: "+err.Error())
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
	sess.Busy.Set(false)
	sess.ActivityLine.Set("")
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
			sh.failChatSendUI(sess, "Rewind failed: "+err.Error())
			return
		}
		sh.postChatUI(sess, func() {
			sess.RemoveRowsAfter(messageID, false)
		})
	}()
}
