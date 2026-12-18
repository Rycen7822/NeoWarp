package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/termback"
	chatui "github.com/Rycen7822/NeoWarp/internal/desktop/chat"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

var (
	shellTermBackMu sync.Mutex
	shellTermBack   = make(map[*Shell]map[string]*paneTermBackController)
)

type paneTermBackController struct {
	sh     *Shell
	sess   *chatui.SessionState
	paneID string

	mu             sync.Mutex
	agent          string
	transcriptPath string
	queue          *termback.PTYSendQueue
	watcher        *termback.Watcher
	transcriptMsgs []sessions.ChatMessage
	ctx            context.Context
	cancel         context.CancelFunc
	closed         bool

	wg     sync.WaitGroup
	active atomic.Bool
}

func newPaneTermBackController(sh *Shell, sess *chatui.SessionState, paneID, agent string) *paneTermBackController {
	parentCtx := context.Background()
	if sh != nil && sh.lifeCtx != nil {
		parentCtx = sh.lifeCtx
	}
	ctx, cancel := context.WithCancel(parentCtx)

	resolvedAgent := resolveTermBackAgent(sh, sess, agent)
	writer := termback.PTYWriterFunc(func(_ context.Context, ptyID, data string) error {
		if sh == nil || sh.workspace == nil {
			return fmt.Errorf("desktop: workspace unavailable")
		}
		return sh.workspace.WritePaneInput(ptyID, data)
	})
	queue := termback.NewPTYSendQueue(writer, termback.DefaultClearConfirmDelay, termback.DefaultSubmitDelay)

	return &paneTermBackController{
		sh:     sh,
		sess:   sess,
		paneID: paneID,
		agent:  resolvedAgent,
		queue:  queue,
		ctx:    ctx,
		cancel: cancel,
	}
}

func resolveTermBackAgent(sh *Shell, sess *chatui.SessionState, agent string) string {
	candidates := []string{agent}
	if sess != nil {
		candidates = append(candidates, sess.AgentID.Peek())
	}
	if sh != nil {
		candidates = append(candidates, sh.Settings().EffectiveChatDefaultAgent())
	}
	for _, raw := range candidates {
		if norm := termback.NormalizeAgent(raw); norm != "" {
			return norm
		}
	}
	return "codex"
}

func (c *paneTermBackController) Active() bool {
	return c != nil && c.active.Load()
}

func (c *paneTermBackController) AttachTranscript(ctx context.Context, transcriptPath, agent string) error {
	if c == nil {
		return fmt.Errorf("desktop: termback controller unavailable")
	}
	cleanPath := strings.TrimSpace(transcriptPath)
	if cleanPath == "" {
		return fmt.Errorf("desktop: transcript path is required")
	}
	if ctx == nil {
		ctx = c.ctx
	}
	if err := termback.GuardWSLPath(ctx, cleanPath, nil); err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return fmt.Errorf("desktop: termback controller closed")
	}
	resolvedAgent := termback.NormalizeAgent(agent)
	if resolvedAgent == "" {
		resolvedAgent = c.agent
	}
	if resolvedAgent == "" {
		resolvedAgent = "codex"
	}
	watchCtx := c.ctx
	c.mu.Unlock()

	watcher, err := termback.NewWatcher(termback.WatchConfig{
		Agent:    resolvedAgent,
		FilePath: cleanPath,
		Callbacks: termback.WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, hasMore bool, _ int64) {
				c.applyTranscriptSnapshot(msgs, hasMore, true)
			},
			OnAppend: func(msgs []sessions.ChatMessage) {
				c.applyTranscriptAppend(msgs)
			},
			OnReplace: func(msgs []sessions.ChatMessage, hasMore bool, _ int64) {
				c.applyTranscriptSnapshot(msgs, hasMore, true)
			},
			OnUnavailable: func(werr error) {
				if werr == nil || !c.active.Load() || c.sh == nil || c.sess == nil {
					return
				}
				msg := "Transcript unavailable: " + werr.Error()
				c.sh.postChatUI(c.sess, func() {
					if c.active.Load() {
						c.sess.Notice.Set(msg)
					}
				})
			},
		},
	})
	if err != nil {
		return err
	}

	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		watcher.Close()
		return fmt.Errorf("desktop: termback controller closed")
	}
	prevWatcher := c.watcher
	c.watcher = watcher
	c.agent = resolvedAgent
	c.transcriptPath = cleanPath
	c.transcriptMsgs = nil
	c.mu.Unlock()

	if prevWatcher != nil {
		prevWatcher.Close()
	}

	c.active.Store(true)
	if c.sh != nil && c.sess != nil {
		lbl := resolvedAgent
		c.sh.postChatUI(c.sess, func() {
			if !c.active.Load() {
				return
			}
			c.sess.AgentID.Set(lbl)
			c.sess.AgentLabel.Set(lbl)
		})
	}
	if err := watcher.Start(watchCtx); err != nil {
		c.active.Store(false)
		return err
	}
	return nil
}

func (c *paneTermBackController) StartDiscovery(ctx context.Context, cwd, agent string) {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	ctrlCtx := c.ctx
	resolvedAgent := termback.NormalizeAgent(agent)
	if resolvedAgent == "" {
		resolvedAgent = c.agent
	}
	c.wg.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.wg.Done()
		discCtx, cancel := context.WithTimeout(ctrlCtx, 3*time.Second)
		defer cancel()
		if ctx != nil && ctx != ctrlCtx && ctx.Done() != nil {
			stop := context.AfterFunc(ctx, cancel)
			defer stop()
		}

		opts := c.buildResolveOptions(cwd, resolvedAgent)
		found, err := termback.ResolveTranscriptPath(discCtx, opts)
		if err != nil || strings.TrimSpace(found) == "" || discCtx.Err() != nil {
			return
		}
		c.mu.Lock()
		skip := c.closed || c.transcriptPath != ""
		c.mu.Unlock()
		if skip {
			return
		}
		_ = c.AttachTranscript(discCtx, found, resolvedAgent)
	}()
}

func (c *paneTermBackController) buildResolveOptions(cwd, agent string) termback.ResolveOptions {
	home, _ := os.UserHomeDir()
	opts := termback.ResolveOptions{
		Agent:    agent,
		CWD:      strings.TrimSpace(cwd),
		Home:     home,
		HostOnly: true,
	}
	if c.sh == nil || c.sh.workspace == nil {
		return opts
	}
	paneSess := c.sh.workspace.SessionForPane(c.paneID)
	if paneSess == nil {
		return opts
	}
	spec := paneSess.Spec()
	if wsl := strings.TrimSpace(spec.WSLDistro); wsl != "" {
		opts.WSLDistro = wsl
		opts.HostOnly = false
	}
	envMap := parseEnvSlice(spec.Env)
	if len(envMap) > 0 {
		opts.Environment = envMap
		opts.HookTranscriptPath = strings.TrimSpace(envMap["NEOWARP_TRANSCRIPT_PATH"])
		opts.SessionID = firstNonEmptyString(
			envMap["NEOWARP_CLI_SESSION_ID"],
			envMap["CLAUDE_SESSION_ID"],
			envMap["CODEX_SESSION_ID"],
			envMap["PI_SESSION_ID"],
		)
	}
	return opts
}

func (c *paneTermBackController) Send(ctx context.Context, text string) bool {
	if c == nil || !c.active.Load() {
		return false
	}
	if strings.TrimSpace(text) == "" {
		return false
	}
	c.mu.Lock()
	if c.closed || c.queue == nil {
		c.mu.Unlock()
		return false
	}
	q := c.queue
	ctrlCtx := c.ctx
	paneID := c.paneID
	c.wg.Add(1)
	c.mu.Unlock()

	sendCtx := ctrlCtx
	var cancel context.CancelFunc
	var stopAfter func() bool
	if ctx != nil && ctx != ctrlCtx && ctx.Done() != nil {
		sendCtx, cancel = context.WithCancel(ctrlCtx)
		stopAfter = context.AfterFunc(ctx, cancel)
	}

	noClear := ""
	handle := q.EnqueueMessage(sendCtx, paneID, text, termback.SendOptions{
		ClearInput: &noClear,
	})
	go func() {
		defer c.wg.Done()
		if stopAfter != nil {
			defer stopAfter()
		}
		if cancel != nil {
			defer cancel()
		}
		_, err := handle.Wait()
		if c.sh == nil || c.sess == nil || !c.active.Load() {
			return
		}
		c.sh.postChatUI(c.sess, func() {
			if !c.active.Load() {
				return
			}
			c.sess.Busy.Set(false)
			c.sess.ActivityLine.Set("")
			if err != nil && ctrlCtx.Err() == nil {
				c.sess.Notice.Set("PTY send failed: " + err.Error())
			}
		})
	}()
	return true
}

func (c *paneTermBackController) Stop(ctx context.Context) bool {
	if c == nil || !c.active.Load() {
		return false
	}
	c.mu.Lock()
	if c.closed || c.queue == nil {
		c.mu.Unlock()
		return false
	}
	q := c.queue
	agent := c.agent
	paneID := c.paneID
	ctrlCtx := c.ctx
	c.mu.Unlock()

	if ctx == nil {
		ctx = ctrlCtx
	}
	return q.SendStop(ctx, paneID, agent) == nil
}

func (c *paneTermBackController) Approve(ctx context.Context) bool {
	if c == nil || !c.active.Load() {
		return false
	}
	c.mu.Lock()
	if c.closed || c.queue == nil {
		c.mu.Unlock()
		return false
	}
	q := c.queue
	agent := c.agent
	paneID := c.paneID
	ctrlCtx := c.ctx
	c.mu.Unlock()

	if ctx == nil {
		ctx = ctrlCtx
	}
	return q.SendApproval(ctx, paneID, agent) == nil
}

func (c *paneTermBackController) Close() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	watcher := c.watcher
	c.watcher = nil
	q := c.queue
	paneID := c.paneID
	cancel := c.cancel
	c.transcriptMsgs = nil
	c.mu.Unlock()

	c.active.Store(false)
	if cancel != nil {
		cancel()
	}
	if watcher != nil {
		watcher.Close()
	}
	if q != nil {
		q.CancelAll(paneID, true)
	}
	c.wg.Wait()
}

func (c *paneTermBackController) applyTranscriptSnapshot(msgs []sessions.ChatMessage, hasMore, replace bool) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.transcriptMsgs = slices.Clone(msgs)
	agent := c.agent
	copyMsgs := slices.Clone(c.transcriptMsgs)
	c.mu.Unlock()

	c.syncAssembledRows(copyMsgs, agent, hasMore, replace)
}

func (c *paneTermBackController) applyTranscriptAppend(msgs []sessions.ChatMessage) {
	if len(msgs) == 0 {
		return
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.transcriptMsgs = append(c.transcriptMsgs, msgs...)
	agent := c.agent
	copyMsgs := slices.Clone(c.transcriptMsgs)
	c.mu.Unlock()

	c.syncAssembledRows(copyMsgs, agent, false, false)
}

func (c *paneTermBackController) syncAssembledRows(
	msgs []sessions.ChatMessage,
	agent string,
	hasMore, replace bool,
) {
	if c.sh == nil || c.sess == nil || !c.active.Load() {
		return
	}
	assembled := termback.AssembleSession(termback.AssembleInput{
		Agent:     agent,
		SessionID: c.sess.SessionID,
		Sources:   termback.AssembleSources{Transcript: msgs},
	})
	rows := chatRowsFromTermBack(assembled.Messages, agent)
	c.sh.postChatUI(c.sess, func() {
		if !c.active.Load() {
			return
		}
		if replace {
			c.sess.Clear()
			c.sess.HasOlderHistory.Set(hasMore)
		}
		for _, row := range rows {
			c.sess.AppendRow(row)
		}
		c.sess.Busy.Set(false)
		c.sess.ActivityLine.Set("")
		c.sess.ScrollToEnd()
	})
}

func chatRowsFromTermBack(msgs []sessions.ChatMessage, agentLabel string) []*chatui.MessageRow {
	rows := make([]*chatui.MessageRow, 0, len(msgs))
	for _, msg := range msgs {
		var textParts []string
		var tools []chatui.ToolBlock
		hasFailure := false
		for _, blk := range msg.Blocks {
			switch blk.Type {
			case sessions.ChatBlockText:
				if blk.Text != "" {
					textParts = append(textParts, blk.Text)
				}
			case sessions.ChatBlockToolCall:
				tools = append(tools, chatui.ToolBlock{
					ID:      blk.CallID,
					Kind:    "tool-call",
					Name:    blk.Name,
					Summary: formatToolInputSummary(blk.Input),
					Status:  chatui.ToolStatusDone,
				})
			case sessions.ChatBlockToolResult:
				st := chatui.ToolStatusDone
				if blk.IsError {
					st = chatui.ToolStatusFailed
					hasFailure = true
				}
				path := ""
				if blk.EditPatch != nil {
					path = blk.EditPatch.FilePath
				}
				tools = append(tools, chatui.ToolBlock{
					ID:     blk.CallID,
					Kind:   "tool-result",
					Path:   path,
					Output: blk.Output,
					Status: st,
				})
			case sessions.ChatBlockImageRef:
				ref := firstNonEmptyString(blk.Path, blk.URL, blk.Alt)
				if ref != "" {
					tools = append(tools, chatui.ToolBlock{
						Kind:        "image",
						Path:        blk.Path,
						Summary:     ref,
						Status:      chatui.ToolStatusDone,
						ViewedImage: blk.Path,
					})
				}
			}
		}
		body := strings.Join(textParts, "\n")
		if body == "" && len(tools) == 0 {
			continue
		}
		row := chatui.NewMessageRow(msg.ID, msg.TurnID, chatRoleFromTranscript(msg.Role), body, false)
		row.AgentLabel = agentLabel
		row.ReportsFailure = hasFailure
		if msg.HasTimestamp && msg.TimestampMs > 0 {
			row.CreatedAt = time.UnixMilli(msg.TimestampMs)
		}
		if len(tools) > 0 {
			row.SetTools(tools)
		}
		rows = append(rows, row)
	}
	return rows
}

func chatRoleFromTranscript(role sessions.ChatRole) chatui.Role {
	switch role {
	case sessions.ChatRoleUser:
		return chatui.RoleUser
	case sessions.ChatRoleReasoning:
		return chatui.RoleReasoning
	case sessions.ChatRoleTool:
		return chatui.RoleTool
	case sessions.ChatRoleSystem:
		return chatui.RoleSystem
	default:
		return chatui.RoleAssistant
	}
}

func formatToolInputSummary(input any) string {
	if input == nil {
		return ""
	}
	if s, ok := input.(string); ok {
		return s
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return fmt.Sprintf("%v", input)
	}
	return string(raw)
}

func parseEnvSlice(env []string) map[string]string {
	if len(env) == 0 {
		return nil
	}
	out := make(map[string]string, len(env))
	for _, entry := range env {
		if k, v, ok := strings.Cut(entry, "="); ok && k != "" {
			out[k] = v
		}
	}
	return out
}

func firstNonEmptyString(vals ...string) string {
	for _, v := range vals {
		if clean := strings.TrimSpace(v); clean != "" {
			return clean
		}
	}
	return ""
}

func (sh *Shell) setPaneTermBack(paneID string, ctrl *paneTermBackController) *paneTermBackController {
	shellTermBackMu.Lock()
	defer shellTermBackMu.Unlock()
	m := shellTermBack[sh]
	if m == nil {
		m = make(map[string]*paneTermBackController)
		shellTermBack[sh] = m
	}
	prev := m[paneID]
	m[paneID] = ctrl
	return prev
}

func (sh *Shell) paneTermBackFor(paneID string) *paneTermBackController {
	shellTermBackMu.Lock()
	defer shellTermBackMu.Unlock()
	if m := shellTermBack[sh]; m != nil {
		return m[paneID]
	}
	return nil
}

func (sh *Shell) takePaneTermBack(paneID string) *paneTermBackController {
	shellTermBackMu.Lock()
	defer shellTermBackMu.Unlock()
	m := shellTermBack[sh]
	if m == nil {
		return nil
	}
	ctrl := m[paneID]
	delete(m, paneID)
	if len(m) == 0 {
		delete(shellTermBack, sh)
	}
	return ctrl
}

func (sh *Shell) takeAllPaneTermBack() []*paneTermBackController {
	shellTermBackMu.Lock()
	defer shellTermBackMu.Unlock()
	m := shellTermBack[sh]
	if len(m) == 0 {
		delete(shellTermBack, sh)
		return nil
	}
	out := make([]*paneTermBackController, 0, len(m))
	for _, ctrl := range m {
		if ctrl != nil {
			out = append(out, ctrl)
		}
	}
	delete(shellTermBack, sh)
	return out
}
