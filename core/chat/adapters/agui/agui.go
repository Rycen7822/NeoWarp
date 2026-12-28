// Package agui implements NeoWarp's pure-Go HTTP POST + SSE adapter for
// external AG-UI Bot engines (zero Node/SDK dependency).
package agui

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const (
	DefaultAuthHeader = "Authorization"
	MaxSSEEventBytes  = 4 * 1024 * 1024
	// MaxToolRounds bounds consecutive pendingToolCallIds continuations in one turn.
	MaxToolRounds       = 64
	DefaultProbeTimeout = 15 * time.Second
)

var (
	ErrInvalidEndpoint    = errors.New("agui: endpoint must be an http or https URL")
	ErrRedirectRefused    = errors.New("agui: upstream 3xx redirect refused")
	ErrSessionClosed      = errors.New("agui: session is closed")
	ErrReadOnlyModeLocked = errors.New("agui: cannot change permission mode during a read-only run")
	ErrToolRoundLimit     = errors.New("agui: exceeded maximum pending tool continuation rounds")
	ErrSSEEventTooLarge   = errors.New("agui: SSE event exceeded maximum byte limit")
	ErrStreamTruncated    = errors.New("agui: SSE stream ended before RUN_FINISHED")
)

// ToolDefinition declares one caller-executed AG-UI tool in RunAgentInput.tools.
type ToolDefinition struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Parameters  map[string]any `json:"parameters,omitempty"`
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments string
}

// ToolExecutor executes an approved pending AG-UI tool call on the host side.
type ToolExecutor func(ctx context.Context, call ToolCall) (output string, err error)

type Message struct {
	ID         string         `json:"id"`
	Role       string         `json:"role"`
	Content    any            `json:"content,omitempty"`
	ToolCalls  []wireToolCall `json:"toolCalls,omitempty"`
	ToolCallID string         `json:"toolCallId,omitempty"`
}

type wireToolCall struct {
	ID       string           `json:"id"`
	Type     string           `json:"type"`
	Function wireToolFunction `json:"function"`
}

type wireToolFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type Adapter struct {
	Endpoint     string
	AuthHeader   string
	AuthToken    string
	HTTPClient   *http.Client
	Tools        []ToolDefinition
	ToolExecutor ToolExecutor
}

func (a *Adapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{
		AdapterID:           "agui-http",
		Provider:            "agui",
		ProtocolTier:        rpcv1.ProtocolTierOfficialRPC,
		ProtocolVersion:     "1.0",
		SupportsSessionLoad: true,
		PermissionModes: []string{
			string(adapters.PermissionAsk),
			string(adapters.PermissionAuto),
			string(adapters.PermissionFullAccess),
		},
		Capabilities: rpcv1.AgentCapabilities{
			NewSession:       true,
			Resume:           true,
			Cancel:           true,
			StructuredEvents: true,
			ToolChanges:      true,
			Approval:         true,
			Usage:            true,
			ReadOnlyGate:     true,
			ToolFreeMode:     true,
		},
	}
}

func (a *Adapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	endpoint := adapters.ResolveCommand(a.Endpoint, cfg.Command)
	if err := validateEndpoint(endpoint); err != nil {
		return nil, err
	}
	authHeader := adapters.ResolveCommand(a.AuthHeader, cfg.Env["AGUI_AUTH_HEADER"], DefaultAuthHeader)
	authToken := adapters.ResolveCommand(a.AuthToken, cfg.Env["AGUI_AUTH_TOKEN"])

	mode := cfg.PermissionMode
	if cfg.ReadOnlyMode != adapters.ReadOnlyNone || mode == "" {
		mode = adapters.PermissionAsk
	}
	threadID := strings.TrimSpace(cfg.SessionID)
	if threadID == "" {
		threadID = "agui-" + randomID()
	}

	var history []Message
	if strings.TrimSpace(cfg.Instructions) != "" {
		history = append(history, Message{
			ID:      "sys-" + randomID(),
			Role:    "system",
			Content: cfg.Instructions,
		})
	}
	tools := append([]ToolDefinition(nil), a.Tools...)

	return &Session{
		endpoint:     endpoint,
		authHeader:   authHeader,
		authToken:    authToken,
		client:       buildNoRedirectClient(a.HTTPClient),
		cfg:          cfg,
		tools:        tools,
		toolExecutor: a.ToolExecutor,
		threadID:     threadID,
		mode:         mode,
		model:        strings.TrimSpace(cfg.Model),
		effort:       strings.TrimSpace(cfg.Effort),
		messages:     history,
	}, nil
}

// ProbeModels queries GET <endpoint>/models without following redirects.
func (a *Adapter) ProbeModels(ctx context.Context, scope catalog.Scope) (catalog.ProbeResult, error) {
	endpoint := strings.TrimSpace(a.Endpoint)
	if acct := strings.TrimSpace(scope.AccountKey); strings.HasPrefix(strings.ToLower(acct), "http://") ||
		strings.HasPrefix(strings.ToLower(acct), "https://") {
		endpoint = acct
	}
	if err := validateEndpoint(endpoint); err != nil {
		return catalog.ProbeResult{}, err
	}
	authToken := strings.TrimSpace(a.AuthToken)
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultProbeTimeout)
		defer cancel()
	}
	modelsURL := strings.TrimRight(endpoint, "/") + "/models"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, modelsURL, nil)
	if err != nil {
		return catalog.ProbeResult{}, scrubError(err, authToken)
	}
	req.Header.Set("Accept", "application/json")
	applyAuthHeader(req, a.AuthHeader, authToken)

	resp, err := buildNoRedirectClient(a.HTTPClient).Do(req)
	if err != nil {
		return catalog.ProbeResult{}, scrubError(err, authToken)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return catalog.ProbeResult{}, ErrRedirectRefused
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return catalog.ProbeResult{UnavailableReason: "unsupported"}, catalog.ErrProbeUnavailable
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return catalog.ProbeResult{UnavailableReason: "signedOut"}, catalog.ErrProbeUnavailable
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return catalog.ProbeResult{}, fmt.Errorf("agui: /models returned HTTP %d", resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return catalog.ProbeResult{}, scrubError(err, authToken)
	}
	type wireModel struct {
		ID                     string   `json:"id"`
		DisplayName            string   `json:"displayName"`
		Name                   string   `json:"name"`
		Efforts                []string `json:"efforts"`
		DefaultEffort          string   `json:"defaultEffort"`
		DefaultEffortSnake     string   `json:"default_effort"`
		DefaultReasoningEffort string   `json:"defaultReasoningEffort"`
		ContextWindow          int      `json:"contextWindow"`
	}
	var doc struct {
		DefaultModel string      `json:"defaultModel"`
		Models       []wireModel `json:"models"`
		Data         []wireModel `json:"data"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return catalog.ProbeResult{}, errors.New("agui: invalid /models JSON response")
	}
	rawModels := make([]wireModel, 0, len(doc.Models)+len(doc.Data))
	rawModels = append(rawModels, doc.Models...)
	rawModels = append(rawModels, doc.Data...)
	var models []catalog.ModelInfo
	for _, m := range rawModels {
		if m.ID == "" {
			continue
		}
		name := m.DisplayName
		if name == "" {
			name = m.Name
		}
		defEff := strings.TrimSpace(m.DefaultEffort)
		if defEff == "" {
			defEff = strings.TrimSpace(m.DefaultEffortSnake)
		}
		if defEff == "" {
			defEff = strings.TrimSpace(m.DefaultReasoningEffort)
		}
		models = append(models, catalog.ModelInfo{
			ID:            m.ID,
			DisplayName:   name,
			Efforts:       append([]string(nil), m.Efforts...),
			DefaultEffort: defEff,
			ContextWindow: m.ContextWindow,
		})
	}
	if len(models) == 0 {
		return catalog.ProbeResult{UnavailableReason: "empty"}, catalog.ErrProbeUnavailable
	}
	def := doc.DefaultModel
	if def == "" {
		def = models[0].ID
	}
	return catalog.ProbeResult{Models: models, DefaultModel: def}, nil
}

type Session struct {
	endpoint     string
	authHeader   string
	authToken    string
	client       *http.Client
	cfg          adapters.SessionConfig
	tools        []ToolDefinition
	toolExecutor ToolExecutor

	sendMu             sync.Mutex
	mu                 sync.Mutex
	threadID           string
	mode               adapters.PermissionMode
	model              string
	effort             string
	instructionsTokens int64
	messages           []Message
	activeCancel       context.CancelFunc
	closed             bool
}

func (s *Session) SessionID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threadID
}

// Messages returns a copy of the session's accumulated AG-UI thread messages.
func (s *Session) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, len(s.messages))
	copy(out, s.messages)
	return out
}

// Send appends a user message, streams the AG-UI POST + SSE run, bridges any
// pendingToolCallIds through approval/execution, and finishes on turn end.
func (s *Session) Send(ctx context.Context, req adapters.PromptRequest) error {
	if ctx == nil {
		ctx = context.Background()
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	userMsg := buildUserMessage(req)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	if req.Model != "" {
		s.model = req.Model
	}
	if req.Effort != "" {
		s.effort = req.Effort
	}
	s.messages = append(s.messages, userMsg)
	runCtx, cancel := context.WithCancel(ctx)
	s.activeCancel = cancel
	s.mu.Unlock()

	defer func() {
		cancel()
		s.mu.Lock()
		s.activeCancel = nil
		s.mu.Unlock()
	}()

	turnID := "run-" + randomID()
	for round := 0; round < MaxToolRounds; round++ {
		pending, err := s.executeSingleRun(runCtx, turnID, round == 0)
		if err != nil {
			return scrubError(err, s.authToken)
		}
		if len(pending) == 0 {
			return nil
		}
		if err := s.resolvePendingToolCalls(runCtx, turnID, pending); err != nil {
			return scrubError(err, s.authToken)
		}
	}
	return ErrToolRoundLimit
}

func (s *Session) Interrupt(_ context.Context) error {
	s.mu.Lock()
	cancel := s.activeCancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// SetModel updates the model and reasoning effort sent in forwardedProps.
func (s *Session) SetModel(_ context.Context, model, effort string) error {
	s.mu.Lock()
	s.model = strings.TrimSpace(model)
	s.effort = strings.TrimSpace(effort)
	s.mu.Unlock()
	return nil
}

func (s *Session) SetPermissionMode(_ context.Context, mode adapters.PermissionMode) error {
	if s.cfg.ReadOnlyMode != adapters.ReadOnlyNone {
		return ErrReadOnlyModeLocked
	}
	s.mu.Lock()
	s.mode = mode
	s.mu.Unlock()
	return nil
}

func (s *Session) Close(_ context.Context) error {
	s.mu.Lock()
	s.closed = true
	cancel := s.activeCancel
	s.activeCancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (s *Session) executeSingleRun(ctx context.Context, turnID string, emitTurnStart bool) ([]ToolCall, error) {
	s.mu.Lock()
	threadID := s.threadID
	model := s.model
	effort := s.effort
	msgs := make([]Message, len(s.messages))
	copy(msgs, s.messages)
	s.mu.Unlock()

	runID := turnID
	if !emitTurnStart {
		runID = "run-" + randomID()
	}
	tools := s.tools
	forwardedProps := map[string]any{}
	if model != "" {
		forwardedProps["model"] = model
		forwardedProps["openbotModel"] = model
	}
	if effort != "" {
		forwardedProps["effort"] = effort
	}
	if s.cfg.ReadOnlyMode == adapters.ReadOnlyToolFree {
		tools = nil
		forwardedProps["openbotToolsOff"] = true
	}
	if tools == nil {
		tools = []ToolDefinition{}
	}

	payload := map[string]any{
		"threadId": threadID,
		"runId":    runID,
		"messages": msgs,
		"tools":    tools,
		"context":  []any{},
		"state":    map[string]any{},
	}
	if len(forwardedProps) > 0 {
		payload["forwardedProps"] = forwardedProps
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, s.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("Accept", "text/event-stream")
	applyAuthHeader(httpReq, s.authHeader, s.authToken)

	resp, err := s.client.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, ErrRedirectRefused
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errSnippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		detail := strings.TrimSpace(scrubString(string(errSnippet), s.authToken))
		if detail != "" {
			return nil, fmt.Errorf("agui: HTTP %d: %s", resp.StatusCode, detail)
		}
		return nil, fmt.Errorf("agui: HTTP %d", resp.StatusCode)
	}

	return s.consumeSSE(ctx, resp.Body, threadID, turnID, runID, emitTurnStart)
}

type sseRunState struct {
	threadID           string
	turnID             string
	runID              string
	emitTurnStart      bool
	turnStarted        bool
	authToken          string
	emit               func(adapters.SessionEvent)
	textBuilder        strings.Builder
	assistantID        string
	toolOrder          []string
	toolByID           map[string]*ToolCall
	toolArgsEmitted    map[string]bool
	toolProducer       map[string]string
	toolResults        map[string]bool
	serverToolResults  []Message
	pendingIDs         []string
	stepSeq            int
	sawStepUsage       bool
	finishedSeen       bool
	instructionsTokens int64
	enrichUsage        func(*adapters.TokenUsage) *adapters.TokenUsage
}

func (st *sseRunState) applyCachedUsage(usage *adapters.TokenUsage) *adapters.TokenUsage {
	if usage == nil {
		return nil
	}
	if st.enrichUsage != nil {
		return st.enrichUsage(usage)
	}
	if usage.InstructionsTokens > 0 {
		st.instructionsTokens = usage.InstructionsTokens
	} else if st.instructionsTokens > 0 {
		usage.InstructionsTokens = st.instructionsTokens
	}
	return usage
}

func (st *sseRunState) flushToolArgs(tcID string) {
	if tcID == "" || st.toolArgsEmitted[tcID] {
		return
	}
	tc := st.toolByID[tcID]
	if tc == nil || strings.TrimSpace(tc.Arguments) == "" {
		return
	}
	st.toolArgsEmitted[tcID] = true
	rawIn := marshalToolArguments(tc.Arguments)
	fp, diffPatch, added, removed := adapters.ExtractToolInputDiff(tc.Name, extractArgFilePath(rawIn), rawIn)
	st.emit(adapters.SessionEvent{
		Kind:            adapters.EventToolUpdate,
		SessionID:       st.threadID,
		TurnID:          st.turnID,
		ItemID:          tcID,
		ProducerAgentID: st.toolProducer[tcID],
		ToolName:        tc.Name,
		RawInput:        rawIn,
		FilePath:        fp,
		DiffPatch:       diffPatch,
		Added:           added,
		Removed:         removed,
	})
}

func marshalToolArguments(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed)
	}
	b, _ := json.Marshal(map[string]any{"raw": trimmed})
	return b
}

func extractArgFilePath(raw json.RawMessage) string {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil {
		return ""
	}
	for _, k := range []string{"file_path", "path", "filepath"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func (st *sseRunState) applyEvent(ev map[string]any) error {
	evType, _ := ev["type"].(string)
	prodID := firstNonEmpty(strField(ev, "producerAgentId"), strField(ev, "subagentId"), strField(ev, "parentToolCallId"))
	switch evType {
	case "RUN_STARTED":
		if prodID == "" && st.emitTurnStart && !st.turnStarted {
			st.turnStarted = true
			st.emit(adapters.SessionEvent{
				Kind:      adapters.EventTurnStarted,
				SessionID: st.threadID,
				TurnID:    st.turnID,
			})
		}
	case "TEXT_MESSAGE_START":
		if prodID == "" {
			if mid := strField(ev, "messageId"); mid != "" {
				st.assistantID = mid
			}
		}
	case "TEXT_MESSAGE_CONTENT":
		delta := strField(ev, "delta")
		if delta != "" {
			if prodID == "" {
				st.textBuilder.WriteString(delta)
			}
			st.emit(adapters.SessionEvent{
				Kind:            adapters.EventTextDelta,
				SessionID:       st.threadID,
				TurnID:          st.turnID,
				ItemID:          firstNonEmpty(strField(ev, "messageId"), st.assistantID),
				ProducerAgentID: prodID,
				Delta:           delta,
			})
		}
	case "REASONING_MESSAGE_CONTENT", "THINKING_TEXT_MESSAGE_CONTENT":
		delta := strField(ev, "delta")
		if delta != "" {
			st.emit(adapters.SessionEvent{
				Kind:            adapters.EventThinkingDelta,
				SessionID:       st.threadID,
				TurnID:          st.turnID,
				ItemID:          strField(ev, "messageId"),
				ProducerAgentID: prodID,
				Delta:           delta,
			})
		}
	case "TOOL_CALL_START":
		tcID := strField(ev, "toolCallId")
		tcName := strField(ev, "toolCallName")
		if tcID != "" {
			if _, exists := st.toolByID[tcID]; !exists {
				st.toolOrder = append(st.toolOrder, tcID)
				st.toolByID[tcID] = &ToolCall{ID: tcID, Name: tcName}
			}
			if prodID != "" {
				st.toolProducer[tcID] = prodID
			}
			st.emit(adapters.SessionEvent{
				Kind:            adapters.EventToolStart,
				SessionID:       st.threadID,
				TurnID:          st.turnID,
				ItemID:          tcID,
				ProducerAgentID: prodID,
				ToolName:        tcName,
			})
		}
	case "TOOL_CALL_ARGS":
		tcID := strField(ev, "toolCallId")
		delta := strField(ev, "delta")
		if tc := st.toolByID[tcID]; tc != nil && delta != "" {
			tc.Arguments += delta
		}
	case "TOOL_CALL_END":
		st.flushToolArgs(strField(ev, "toolCallId"))
	case "TOOL_CALL_RESULT":
		tcID := strField(ev, "toolCallId")
		content := strField(ev, "content")
		if tcID != "" {
			st.flushToolArgs(tcID)
			st.toolResults[tcID] = true
			var rawOut json.RawMessage
			if content != "" {
				rawOut, _ = json.Marshal(content)
			}
			name := ""
			if tc := st.toolByID[tcID]; tc != nil {
				name = tc.Name
			}
			effProd := firstNonEmpty(prodID, st.toolProducer[tcID])
			if effProd != "" {
				st.toolProducer[tcID] = effProd
			}
			fp, diffPatch, added, removed := adapters.ExtractToolOutputDiff("", rawOut)
			st.emit(adapters.SessionEvent{
				Kind:            adapters.EventToolEnd,
				SessionID:       st.threadID,
				TurnID:          st.turnID,
				ItemID:          tcID,
				ProducerAgentID: effProd,
				ToolName:        name,
				RawOutput:       rawOut,
				FilePath:        fp,
				DiffPatch:       diffPatch,
				Added:           added,
				Removed:         removed,
			})
			if effProd == "" {
				st.serverToolResults = append(st.serverToolResults, Message{
					ID:         firstNonEmpty(strField(ev, "messageId"), "tool-"+randomID()),
					Role:       "tool",
					ToolCallID: tcID,
					Content:    content,
				})
			}
		}
	case "RUN_ERROR":
		msg := scrubString(firstNonEmpty(strField(ev, "message"), "AG-UI run failed"), st.authToken)
		st.emit(adapters.SessionEvent{
			Kind:      adapters.EventError,
			SessionID: st.threadID,
			TurnID:    st.turnID,
			IsError:   true,
			Detail:    msg,
		})
		return errors.New("agui: " + msg)
	case "STEP_FINISHED", "TEXT_MESSAGE_END", "CUSTOM":
		if prodID == "" {
			st.stepSeq++
			stepKey := fmt.Sprintf("%s:s%d", st.runID, st.stepSeq)
			if usage := st.applyCachedUsage(extractUsage(ev, stepKey, false)); usage != nil {
				st.sawStepUsage = true
				st.emit(adapters.SessionEvent{
					Kind:      adapters.EventUsage,
					SessionID: st.threadID,
					TurnID:    st.turnID,
					Usage:     usage,
				})
			}
		}
	case "RUN_FINISHED":
		st.finishedSeen = true
		if usage := st.applyCachedUsage(extractUsage(ev, st.runID, st.emitTurnStart)); usage != nil {
			if st.sawStepUsage {
				usage.TurnCumulative = true
			}
			st.emit(adapters.SessionEvent{
				Kind:      adapters.EventUsage,
				SessionID: st.threadID,
				TurnID:    st.turnID,
				Usage:     usage,
			})
		}
		st.pendingIDs = extractPendingToolCallIDs(ev)
	}
	return nil
}

func (s *Session) enrichUsage(usage *adapters.TokenUsage) *adapters.TokenUsage {
	if usage == nil {
		return nil
	}
	s.mu.Lock()
	if usage.InstructionsTokens > 0 {
		s.instructionsTokens = usage.InstructionsTokens
	} else if s.instructionsTokens > 0 {
		usage.InstructionsTokens = s.instructionsTokens
	}
	s.mu.Unlock()
	return usage
}

func (s *Session) emit(ev adapters.SessionEvent) {
	if s.cfg.OnEvent != nil {
		s.cfg.OnEvent(ev)
	}
}

func (s *Session) consumeSSE(
	ctx context.Context,
	r io.Reader,
	threadID, turnID, runID string,
	emitTurnStart bool,
) ([]ToolCall, error) {
	reader := bufio.NewReaderSize(r, 16*1024)
	st := &sseRunState{
		threadID:        threadID,
		turnID:          turnID,
		runID:           runID,
		emitTurnStart:   emitTurnStart,
		authToken:       s.authToken,
		emit:            s.emit,
		enrichUsage:     s.enrichUsage,
		toolByID:        make(map[string]*ToolCall),
		toolArgsEmitted: make(map[string]bool),
		toolProducer:    make(map[string]string),
		toolResults:     make(map[string]bool),
	}

	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, eof, err := readNextSSEData(reader, MaxSSEEventBytes)
		if err != nil {
			return nil, err
		}
		if len(data) > 0 {
			var ev map[string]any
			if json.Unmarshal(data, &ev) == nil {
				if err := st.applyEvent(ev); err != nil {
					return nil, err
				}
			}
		}
		if eof {
			break
		}
	}

	if !st.finishedSeen {
		return nil, ErrStreamTruncated
	}
	for _, id := range st.toolOrder {
		st.flushToolArgs(id)
	}
	s.recordAssistantTurn(st.assistantID, st.textBuilder.String(), st.toolOrder, st.toolByID, st.toolProducer)
	for _, msg := range st.serverToolResults {
		s.appendMessage(msg)
	}

	var pending []ToolCall
	seenPending := make(map[string]bool, len(st.pendingIDs))
	for _, id := range st.pendingIDs {
		if id == "" || st.toolResults[id] || seenPending[id] {
			continue
		}
		seenPending[id] = true
		if tc := st.toolByID[id]; tc != nil {
			pending = append(pending, *tc)
		} else {
			pending = append(pending, ToolCall{ID: id})
		}
	}
	if len(pending) == 0 {
		s.emit(adapters.SessionEvent{
			Kind:       adapters.EventTurnCompleted,
			SessionID:  threadID,
			TurnID:     turnID,
			StopReason: "finished",
		})
	}
	return pending, nil
}

func (s *Session) recordAssistantTurn(
	assistantID, text string,
	toolOrder []string,
	toolByID map[string]*ToolCall,
	toolProducer map[string]string,
) {
	var calls []wireToolCall
	for _, id := range toolOrder {
		if strings.TrimSpace(toolProducer[id]) != "" {
			continue
		}
		tc := toolByID[id]
		if tc == nil {
			continue
		}
		calls = append(calls, wireToolCall{
			ID:   tc.ID,
			Type: "function",
			Function: wireToolFunction{
				Name:      tc.Name,
				Arguments: tc.Arguments,
			},
		})
	}
	if text == "" && len(calls) == 0 {
		return
	}
	if assistantID == "" {
		assistantID = "asst-" + randomID()
	}
	s.appendMessage(Message{
		ID:        assistantID,
		Role:      "assistant",
		Content:   text,
		ToolCalls: calls,
	})
}

func (s *Session) executePendingToolCall(
	ctx context.Context,
	mode adapters.PermissionMode,
	tc ToolCall,
) (string, bool, error) {
	if s.cfg.ReadOnlyMode == adapters.ReadOnlyToolFree {
		return "tool execution denied in tool-free mode", true, nil
	}
	approved := mode == adapters.PermissionFullAccess && s.cfg.ReadOnlyMode == adapters.ReadOnlyNone
	if !approved {
		if s.cfg.OnInboundRequest == nil {
			return "no approval handler installed", true, nil
		}
		payload, _ := json.Marshal(map[string]any{
			"toolCallId": tc.ID,
			"toolName":   tc.Name,
			"arguments":  tc.Arguments,
		})
		dec, err := s.cfg.OnInboundRequest(ctx, adapters.InboundRequest{
			RequestID: tc.ID,
			Kind:      "tool_call",
			Method:    "agui/pending_tool_call",
			ToolName:  tc.Name,
			ToolUseID: tc.ID,
			Payload:   payload,
		})
		if err != nil {
			if ctx.Err() != nil {
				return "", false, ctx.Err()
			}
			return scrubString(err.Error(), s.authToken), true, nil
		}
		if !dec.Allow || dec.Cancel {
			if dec.Reason != "" {
				return dec.Reason, true, nil
			}
			return "denied by approval policy", true, nil
		}
	}
	if s.toolExecutor == nil {
		return "no tool executor configured", true, nil
	}
	out, execErr := s.toolExecutor(ctx, tc)
	if execErr != nil {
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		return scrubString(execErr.Error(), s.authToken), true, nil
	}
	return out, false, nil
}

func (s *Session) resolvePendingToolCalls(ctx context.Context, runID string, pending []ToolCall) error {
	s.mu.Lock()
	mode := s.mode
	threadID := s.threadID
	s.mu.Unlock()

	for i, tc := range pending {
		if err := ctx.Err(); err != nil {
			s.appendCanceledToolResults(threadID, runID, pending[i:])
			return err
		}
		resultText, isErr, err := s.executePendingToolCall(ctx, mode, tc)
		if err != nil {
			s.appendCanceledToolResults(threadID, runID, pending[i:])
			return err
		}

		rawOut, _ := json.Marshal(resultText)
		var fp, diffPatch string
		var added, removed int
		if !isErr {
			fp, diffPatch, added, removed = adapters.ExtractToolOutputDiff("", rawOut)
		}
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventToolEnd,
			SessionID: threadID,
			TurnID:    runID,
			ItemID:    tc.ID,
			ToolName:  tc.Name,
			RawOutput: rawOut,
			IsError:   isErr,
			FilePath:  fp,
			DiffPatch: diffPatch,
			Added:     added,
			Removed:   removed,
		})
		s.appendMessage(Message{
			ID:         "tool-" + randomID(),
			Role:       "tool",
			ToolCallID: tc.ID,
			Content:    resultText,
		})
	}
	return nil
}

func (s *Session) appendCanceledToolResults(
	threadID, runID string,
	remaining []ToolCall,
) {
	const canceledText = "tool execution canceled"
	rawOut, _ := json.Marshal(canceledText)
	for _, tc := range remaining {
		s.emit(adapters.SessionEvent{
			Kind:      adapters.EventToolEnd,
			SessionID: threadID,
			TurnID:    runID,
			ItemID:    tc.ID,
			ToolName:  tc.Name,
			RawOutput: rawOut,
			IsError:   true,
		})
		s.appendMessage(Message{
			ID:         "tool-" + randomID(),
			Role:       "tool",
			ToolCallID: tc.ID,
			Content:    canceledText,
		})
	}
}

func (s *Session) appendMessage(msg Message) {
	s.mu.Lock()
	s.messages = append(s.messages, msg)
	s.mu.Unlock()
}

func readNextSSEData(r *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var dataLines []string
	total := 0
	for {
		line, err := readBoundedSSELine(r, maxBytes-total)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, false, err
		}
		eof := errors.Is(err, io.EOF)
		trimmed := strings.TrimPrefix(strings.TrimRight(line, "\r\n"), "\uFEFF")
		if trimmed == "" {
			if len(dataLines) > 0 {
				return []byte(strings.Join(dataLines, "\n")), eof, nil
			}
			if eof {
				return nil, true, nil
			}
			continue
		}
		if strings.HasPrefix(trimmed, "data:") {
			val := trimmed[5:]
			if strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			total += len(val) + 1
			if total > maxBytes {
				return nil, false, ErrSSEEventTooLarge
			}
			dataLines = append(dataLines, val)
		}
		if eof {
			if len(dataLines) > 0 {
				return []byte(strings.Join(dataLines, "\n")), true, nil
			}
			return nil, true, nil
		}
	}
}

func readBoundedSSELine(r *bufio.Reader, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		return "", ErrSSEEventTooLarge
	}
	var buf bytes.Buffer
	for {
		frag, err := r.ReadSlice('\n')
		if buf.Len()+len(frag) > maxBytes {
			return "", ErrSSEEventTooLarge
		}
		buf.Write(frag)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf.String(), err
	}
}

func buildUserMessage(req adapters.PromptRequest) Message {
	var parts []map[string]any
	for _, p := range req.Parts {
		if p.Type == "image" && p.Data != "" {
			parts = append(parts, map[string]any{
				"type":     "binary",
				"mimeType": p.MIMEType,
				"data":     p.Data,
			})
		} else if p.Text != "" {
			parts = append(parts, map[string]any{
				"type": "text",
				"text": p.Text,
			})
		}
	}
	if len(parts) > 0 {
		if req.Text != "" {
			parts = append(parts, map[string]any{"type": "text", "text": req.Text})
		}
		return Message{ID: "usr-" + randomID(), Role: "user", Content: parts}
	}
	return Message{ID: "usr-" + randomID(), Role: "user", Content: req.Text}
}

func extractPendingToolCallIDs(ev map[string]any) []string {
	var rawList []any
	if outcome, ok := ev["outcome"].(map[string]any); ok {
		rawList, _ = outcome["pendingToolCallIds"].([]any)
	}
	if len(rawList) == 0 {
		rawList, _ = ev["pendingToolCallIds"].([]any)
	}
	out := make([]string, 0, len(rawList))
	for _, item := range rawList {
		if s, ok := item.(string); ok && s != "" {
			out = append(out, s)
		}
	}
	return out
}

func extractUsage(ev map[string]any, runID string, firstRound bool) *adapters.TokenUsage {
	rawUsage, exists := ev["usage"]
	if !exists || rawUsage == nil {
		return nil
	}
	var entries []map[string]any
	switch u := rawUsage.(type) {
	case map[string]any:
		entries = append(entries, u)
	case []any:
		for _, item := range u {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	default:
		return nil
	}
	var sumIn, sumOut, sumCacheRead, sumCacheWrite int64
	var lastTotal, lastInstr, lastConv, win int64
	validSteps := 0
	for _, m := range entries {
		rawIn := int64Field(m, "inputTokens", "promptTokens", "input_tokens")
		rawOut := int64Field(m, "outputTokens", "completionTokens", "output_tokens")
		thought := int64Field(m, "thoughtTokens", "reasoningTokens", "reasoning_tokens")
		cacheRead := int64Field(m,
			"cachedReadTokens", "cacheReadTokens", "cache_read_tokens",
			"cache_read_input_tokens", "cachedInputTokens", "cached_input_tokens",
			"cachedTokens", "cached_tokens",
		)
		fromPromptDetails := false
		if cacheRead == 0 {
			if det, ok := m["prompt_tokens_details"].(map[string]any); ok {
				cacheRead = int64Field(det, "cached_tokens", "cachedTokens")
				fromPromptDetails = cacheRead > 0
			} else if det, ok := m["input_tokens_details"].(map[string]any); ok {
				cacheRead = int64Field(det, "cached_tokens", "cachedTokens")
				fromPromptDetails = cacheRead > 0
			}
		}
		cacheWrite := int64Field(m,
			"cachedWriteTokens", "cacheWriteTokens", "cache_write_tokens",
			"cache_creation_input_tokens", "cacheWriteInputTokens",
		)
		rawTotal := int64Field(m, "totalTokens", "total_tokens")
		if w := int64Field(m, "contextWindow", "context_window", "modelContextWindow", "maxContextTokens"); w > win {
			win = w
		}
		if rawIn <= 0 && rawOut <= 0 && cacheRead <= 0 && cacheWrite <= 0 && rawTotal <= 0 && thought <= 0 {
			continue
		}
		validSteps++
		disjointDefault := !fromPromptDetails && int64Field(m, "promptTokens") == 0
		normIn, normOut, normTotal := adapters.NormalizeUsageCounts(
			rawIn, rawOut, cacheRead, cacheWrite, thought, rawTotal, disjointDefault,
		)
		sumIn += normIn
		sumOut += normOut
		sumCacheRead += max(cacheRead, 0)
		sumCacheWrite += max(cacheWrite, 0)
		lastTotal = normTotal
		if v := int64Field(m, "instructionsTokens", "instructions_tokens"); v > 0 {
			lastInstr = v
		} else if s := int64Field(m, "systemTokens", "system_tokens") + int64Field(m, "toolsTokens", "tools_tokens"); s > 0 {
			lastInstr = s
		}
		if c := int64Field(m, "conversationTokens", "conversation_tokens"); c > 0 {
			lastConv = c
		}
	}
	if validSteps == 0 && win == 0 {
		return nil
	}
	usage := &adapters.TokenUsage{
		InputTokens:        sumIn,
		OutputTokens:       sumOut,
		CacheReadTokens:    sumCacheRead,
		CacheWriteTokens:   sumCacheWrite,
		TotalTokens:        lastTotal,
		ContextWindow:      win,
		InstructionsTokens: lastInstr,
		ConversationTokens: lastConv,
	}
	if runID != "" {
		usage.UsageKey = "agui-run:" + runID
	}
	if validSteps > 1 && firstRound {
		usage.TurnCumulative = true
	}
	return usage
}

func int64Field(m map[string]any, keys ...string) int64 {
	for _, k := range keys {
		if v, ok := m[k].(float64); ok {
			return int64(v)
		}
	}
	return 0
}

func strField(m map[string]any, key string) string {
	v, _ := m[key].(string)
	return v
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func validateEndpoint(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return ErrInvalidEndpoint
	}
	return nil
}

func applyAuthHeader(req *http.Request, headerName, token string) {
	if token == "" {
		return
	}
	name := strings.TrimSpace(headerName)
	if name == "" {
		name = DefaultAuthHeader
	}
	if strings.EqualFold(name, "Authorization") && !strings.HasPrefix(strings.ToLower(token), "bearer ") {
		req.Header.Set(name, "Bearer "+token)
		return
	}
	req.Header.Set(name, token)
}

func buildNoRedirectClient(base *http.Client) *http.Client {
	var c http.Client
	if base != nil {
		c = *base
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return &c
}

func scrubString(s, secret string) string {
	if secret == "" || s == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[redacted]")
}

func scrubError(err error, secret string) error {
	if err == nil || secret == "" {
		return err
	}
	if !strings.Contains(err.Error(), secret) {
		return err
	}
	return errors.New(scrubString(err.Error(), secret))
}

func randomID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
