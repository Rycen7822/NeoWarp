package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/i18n"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/egoist/mygo/ui"
)

const maxPendingChatUIUpdates = 64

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
	sess.ScrollToEnd()
}

func (sh *Shell) effectiveChatAgent(sess *chatui.SessionState) string {
	return firstNonEmptyString(sess.AgentID.Peek(), sh.Settings().EffectiveChatDefaultAgent(), "codex")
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
		displayText = sh.formatAttachmentSummary(payload.Attachments)
	}
	msgID := fmt.Sprintf("u-%d", time.Now().UnixNano())
	userRow := chatui.NewMessageRow(msgID, "", chatui.RoleUser, displayText, false)
	sess.AppendRow(userRow)
	sh.resetChatComposerForSend(sess)

	go sh.dispatchChatPayloadAsync(sess, msgID, text, payload)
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
	msgID, text string,
	payload chatui.SendPayload,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
	if err != nil {
		sh.failChatSendUI(sess, sh.T(i18n.KeyShellDaemonUnavailable)+err.Error())
		return
	}

	provider := sh.effectiveChatAgent(sess)
	binding, _ := sh.chatSessionBinding(sess.SessionID)
	wsRoot := firstNonEmptyString(binding.WorkspaceDir, sh.effectiveChatWorkspaceDir())

	if err := ensureRemoteChatSession(
		ctx, client, sess.SessionID, wsRoot, binding.WorkspaceID, binding.EnvID, provider, sess.Title.Peek(),
	); err != nil {
		sh.failChatSendUI(sess, sh.T(i18n.KeyShellCreateChatSessionFailed)+err.Error())
		return
	}
	_ = client.Call(ctx, rpcv1.MethodChatSubscribe, map[string]any{"session_id": sess.SessionID}, nil)
	if binding.WorkspaceID != "" {
		sh.scheduleProjectsCatalogRefresh()
	}
	sh.maybeAutoTitleBotSession(ctx, client, sess.SessionID, text)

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
				sh.failChatSendUI(sess, sh.T(i18n.KeyShellAttachmentUploadFailed)+err.Error())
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
		sh.failChatSendUI(sess, sh.T(i18n.KeyShellSendFailed)+err.Error())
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
	curAgent := sh.effectiveChatAgent(sess)
	targetAgent, targetModel := nextHandoffTarget(sess, curAgent)
	permMode := string(sess.PermissionMode.Peek())
	binding, _ := sh.chatSessionBinding(sess.SessionID)
	wsRoot := firstNonEmptyString(binding.WorkspaceDir, sh.effectiveChatWorkspaceDir())
	title := sess.Title.Peek()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		var res struct {
			FromAgent   string `json:"from_agent"`
			TargetAgent string `json:"target_agent"`
		}
		client, err := sh.wb.ade.EnsureDaemonRunning(ctx, nil)
		if err == nil {
			params := map[string]any{
				"session_id":      sess.SessionID,
				"target_agent":    targetAgent,
				"target_model":    targetModel,
				"permission_mode": permMode,
			}
			err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
			var rpcErr *rpcv1.Error
			if errors.As(err, &rpcErr) && rpcErr.Code == rpcv1.CodeNotFound {
				if ensureErr := ensureRemoteChatSession(
					ctx, client, sess.SessionID, wsRoot, binding.WorkspaceID, binding.EnvID, curAgent, title,
				); ensureErr == nil {
					err = client.Call(ctx, rpcv1.MethodChatSessionHandoff, params, &res)
				}
			}
		}
		if err != nil {
			sh.postChatUI(sess, func() {
				sess.Notice.Set(sh.T(i18n.KeyShellHandoffFailed) + err.Error())
			})
			return
		}
		nextAgent := firstNonEmptyString(res.TargetAgent, targetAgent)
		sh.postChatUI(sess, func() {
			sess.AgentID.Set(nextAgent)
			sess.AgentLabel.Set(chatui.AgentDisplayName(nextAgent))
			if targetModel != "" {
				sess.ModelID.Set(targetModel)
				sess.ModelLabel.Set(targetModel)
			} else {
				sess.ModelID.Set("")
				sess.ModelLabel.Set("Default")
				sess.Effort.Set("")
			}
			if !strings.EqualFold(sess.ModelsAgent.Peek(), nextAgent) {
				sess.Models.Set(nil)
				sess.ModelsAgent.Set("")
			}
			sess.Notice.Set(sh.Tf(i18n.KeyShellHandedOffToS, chatui.AgentDisplayName(nextAgent)))
		})
		sh.fetchChatModelsAsync(sess, nextAgent, false, false)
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
	agent := strings.ToLower(strings.TrimSpace(agentID))
	if agent == "" {
		agent = strings.ToLower(strings.TrimSpace(sh.effectiveChatAgent(sess)))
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
