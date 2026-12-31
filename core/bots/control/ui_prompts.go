package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// UIPromptModeAwaitAnswer blocks Create until submitted, declined, timed out, or not_drawn.
	UIPromptModeAwaitAnswer = "await_answer"
	// UIPromptModeAnswerLater returns immediately and persists pending prompts across restarts.
	UIPromptModeAnswerLater = "answer_later"
	// MaxNotDrawnRetries caps automatic redraw retries after client render failures.
	MaxNotDrawnRetries = 2
	// PendingUIPromptsFileName is the atomic JSON filename inside a bot home directory.
	PendingUIPromptsFileName = "pending_ui_prompts.json"

	uiPromptStatusPending   = "pending"
	uiPromptStatusSubmitted = "submitted"
	uiPromptStatusDeclined  = "declined"
	uiPromptStatusNotDrawn  = "not_drawn"
	uiPromptStatusTimedOut  = "timed_out"
	uiPromptStatusCanceled  = "canceled"

	pendingUIPromptsSchemaVersion = 1
	maxTrackedPromptHistory       = 256
)

var (
	ErrUIPromptNotFound         = errors.New("bots/control: UI prompt not found")
	ErrUIPromptAlreadyResolved  = errors.New("bots/control: UI prompt already resolved")
	ErrNotDrawnRetry            = errors.New("bots/control: UI prompt not drawn; retry redraw")
	ErrNotDrawnRetriesExhausted = errors.New("bots/control: UI prompt not_drawn retry limit exhausted")
)

type UIPromptRequest struct {
	ID            string        `json:"id,omitempty"`
	BotID         string        `json:"bot_id"`
	SessionID     string        `json:"session_id,omitempty"`
	HomeDir       string        `json:"home_dir,omitempty"`
	Mode          string        `json:"mode,omitempty"`
	Title         string        `json:"title"`
	OpenUISource  string        `json:"openui_source"`
	AllowNoteOnly bool          `json:"allow_note_only,omitempty"`
	Timeout       time.Duration `json:"-"`
	TimeoutMs     int64         `json:"timeout_ms,omitempty"`
	RetryOf       string        `json:"retry_of,omitempty"`
}

type UIPromptAnswer struct {
	Summary  string         `json:"summary,omitempty"`
	Data     map[string]any `json:"data,omitempty"`
	Note     string         `json:"note,omitempty"`
	Declined bool           `json:"declined,omitempty"`
}

type UIPromptRecord struct {
	ID            string   `json:"id"`
	BotID         string   `json:"bot_id"`
	SessionID     string   `json:"session_id,omitempty"`
	Mode          string   `json:"mode"`
	Title         string   `json:"title"`
	OpenUISource  string   `json:"openui_source"`
	AllowNoteOnly bool     `json:"allow_note_only"`
	Status        string   `json:"status"`
	NotDrawnCount int      `json:"not_drawn_count,omitempty"`
	Diagnostics   []string `json:"diagnostics,omitempty"`
	CreatedAt     string   `json:"created_at"`
	UpdatedAt     string   `json:"updated_at"`
}

type UIPromptOutcome struct {
	Prompt   UIPromptRecord  `json:"prompt"`
	Answer   *UIPromptAnswer `json:"answer,omitempty"`
	CanRetry bool            `json:"can_retry,omitempty"`
}

type NotDrawnResult struct {
	Prompt        UIPromptRecord `json:"prompt"`
	CanRetry      bool           `json:"can_retry"`
	NotDrawnCount int            `json:"not_drawn_count"`
	MaxRetries    int            `json:"max_retries"`
}

type UIPromptBrokerOptions struct {
	ResolveHomeDir func(botID string) string
	ListHomeDirs   func() map[string]string
	Now            func() time.Time
}

type uiPromptWaitSignal struct {
	answer      *UIPromptAnswer
	notDrawn    bool
	canRetry    bool
	diagnostics []string
	record      UIPromptRecord
}

type pendingUIPromptEntry struct {
	record  UIPromptRecord
	homeDir string
	waitCh  chan uiPromptWaitSignal
}

type pendingUIPromptsFileDoc struct {
	Version int              `json:"version"`
	Prompts []UIPromptRecord `json:"prompts"`
}

// UIPromptBroker coordinates blocking (await_answer) and restart-durable deferred
// (answer_later) interactive OpenUI prompts with bounded not_drawn redraw tracking.
type UIPromptBroker struct {
	opts UIPromptBrokerOptions

	mu             sync.Mutex
	pending        map[string]*pendingUIPromptEntry
	botHomes       map[string]string
	hydrated       map[string]bool
	resolvedIDs    map[string]struct{}
	resolvedOrder  []string
	notDrawnCounts map[string]int
	notDrawnOrder  []string
	nowFn          func() time.Time
}

func NewUIPromptBroker(opts UIPromptBrokerOptions) *UIPromptBroker {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &UIPromptBroker{
		opts:           opts,
		pending:        make(map[string]*pendingUIPromptEntry),
		botHomes:       make(map[string]string),
		hydrated:       make(map[string]bool),
		resolvedIDs:    make(map[string]struct{}),
		notDrawnCounts: make(map[string]int),
		nowFn:          nowFn,
	}
}

// Create registers a pending prompt: await_answer blocks until resolved, cancelled,
// or not_drawn; answer_later persists atomically and returns immediately.
func (b *UIPromptBroker) Create(ctx context.Context, req UIPromptRequest) (UIPromptOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	botID := strings.TrimSpace(req.BotID)
	source := strings.TrimSpace(req.OpenUISource)
	if botID == "" {
		return UIPromptOutcome{}, fmt.Errorf("%w: bot_id is required", ErrInvalidArgument)
	}
	if source == "" {
		return UIPromptOutcome{}, fmt.Errorf("%w: openui_source is required", ErrInvalidArgument)
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = UIPromptModeAwaitAnswer
	}
	if mode != UIPromptModeAwaitAnswer && mode != UIPromptModeAnswerLater {
		return UIPromptOutcome{}, fmt.Errorf("%w: unsupported mode %q", ErrInvalidArgument, req.Mode)
	}

	homeDir := strings.TrimSpace(req.HomeDir)
	if homeDir == "" && b.opts.ResolveHomeDir != nil {
		homeDir = strings.TrimSpace(b.opts.ResolveHomeDir(botID))
	}
	if homeDir != "" {
		if err := b.hydrateBotHome(botID, homeDir); err != nil {
			return UIPromptOutcome{}, err
		}
	}

	timeout := req.Timeout
	if timeout <= 0 && req.TimeoutMs > 0 {
		timeout = time.Duration(req.TimeoutMs) * time.Millisecond
	}

	nowStr := b.nowFn().UTC().Format(time.RFC3339Nano)
	id := strings.TrimSpace(req.ID)
	if id == "" {
		id = newCtrlID("uip")
	}
	retryKey := strings.TrimSpace(req.RetryOf)

	b.mu.Lock()
	priorNotDrawn := 0
	if retryKey != "" {
		priorNotDrawn = b.notDrawnCounts[retryKey]
	} else if c, ok := b.notDrawnCounts[id]; ok {
		priorNotDrawn = c
	}
	if priorNotDrawn > MaxNotDrawnRetries {
		b.mu.Unlock()
		return UIPromptOutcome{CanRetry: false}, fmt.Errorf(
			"%w: prior attempts=%d exceeds max=%d",
			ErrNotDrawnRetriesExhausted, priorNotDrawn, MaxNotDrawnRetries,
		)
	}
	if _, exists := b.pending[id]; exists {
		b.mu.Unlock()
		return UIPromptOutcome{}, fmt.Errorf("%w: prompt %q already pending", ErrInvalidArgument, id)
	}
	if homeDir != "" {
		b.botHomes[botID] = homeDir
	} else {
		homeDir = b.botHomes[botID]
	}

	rec := UIPromptRecord{
		ID:            id,
		BotID:         botID,
		SessionID:     strings.TrimSpace(req.SessionID),
		Mode:          mode,
		Title:         strings.TrimSpace(req.Title),
		OpenUISource:  source,
		AllowNoteOnly: req.AllowNoteOnly,
		Status:        uiPromptStatusPending,
		NotDrawnCount: priorNotDrawn,
		CreatedAt:     nowStr,
		UpdatedAt:     nowStr,
	}
	entry := &pendingUIPromptEntry{
		record:  rec,
		homeDir: homeDir,
	}
	if mode == UIPromptModeAwaitAnswer {
		entry.waitCh = make(chan uiPromptWaitSignal, 1)
	}
	b.pending[id] = entry
	var deferredSnapshot []UIPromptRecord
	if mode == UIPromptModeAnswerLater && homeDir != "" {
		deferredSnapshot = b.collectDeferredLocked(botID)
	}
	b.mu.Unlock()

	if mode == UIPromptModeAnswerLater {
		if homeDir != "" {
			if err := savePendingUIPrompts(homeDir, deferredSnapshot); err != nil {
				b.mu.Lock()
				delete(b.pending, id)
				b.mu.Unlock()
				return UIPromptOutcome{}, err
			}
		}
		return UIPromptOutcome{Prompt: cloneUIPromptRecord(rec)}, nil
	}

	waitCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		waitCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	select {
	case sig := <-entry.waitCh:
		if sig.notDrawn {
			out := UIPromptOutcome{
				Prompt:   cloneUIPromptRecord(sig.record),
				CanRetry: sig.canRetry,
			}
			diagMsg := strings.Join(sig.diagnostics, "; ")
			if !sig.canRetry {
				if diagMsg != "" {
					return out, fmt.Errorf("%w: %s", ErrNotDrawnRetriesExhausted, diagMsg)
				}
				return out, ErrNotDrawnRetriesExhausted
			}
			if diagMsg != "" {
				return out, fmt.Errorf("%w: %s", ErrNotDrawnRetry, diagMsg)
			}
			return out, ErrNotDrawnRetry
		}
		return UIPromptOutcome{
			Prompt: cloneUIPromptRecord(sig.record),
			Answer: cloneUIPromptAnswer(sig.answer),
		}, nil
	case <-waitCtx.Done():
		b.mu.Lock()
		if cur, stillPending := b.pending[id]; stillPending && cur == entry {
			delete(b.pending, id)
			rec.UpdatedAt = b.nowFn().UTC().Format(time.RFC3339Nano)
			if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
				rec.Status = uiPromptStatusTimedOut
			} else {
				rec.Status = uiPromptStatusCanceled
			}
			b.mu.Unlock()
			return UIPromptOutcome{Prompt: cloneUIPromptRecord(rec)}, waitCtx.Err()
		}
		b.mu.Unlock()
		select {
		case sig := <-entry.waitCh:
			if sig.notDrawn {
				out := UIPromptOutcome{Prompt: cloneUIPromptRecord(sig.record), CanRetry: sig.canRetry}
				if !sig.canRetry {
					return out, ErrNotDrawnRetriesExhausted
				}
				return out, ErrNotDrawnRetry
			}
			return UIPromptOutcome{
				Prompt: cloneUIPromptRecord(sig.record),
				Answer: cloneUIPromptAnswer(sig.answer),
			}, nil
		default:
			return UIPromptOutcome{Prompt: cloneUIPromptRecord(rec)}, waitCtx.Err()
		}
	}
}

// Submit resolves a pending UI prompt with a structured answer and clears any
// persisted deferred entry on disk.
func (b *UIPromptBroker) Submit(id string, answer UIPromptAnswer) (UIPromptRecord, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return UIPromptRecord{}, fmt.Errorf("%w: id is required", ErrInvalidArgument)
	}
	if answer.Declined {
		return b.Decline(targetID, answer.Note)
	}
	b.hydrateIfMissing(targetID)

	b.mu.Lock()
	entry, ok := b.pending[targetID]
	if !ok {
		_, resolved := b.resolvedIDs[targetID]
		b.mu.Unlock()
		if resolved {
			return UIPromptRecord{}, ErrUIPromptAlreadyResolved
		}
		return UIPromptRecord{}, fmt.Errorf("%w: %s", ErrUIPromptNotFound, targetID)
	}
	delete(b.pending, targetID)
	b.recordResolvedLocked(targetID)
	entry.record.Status = uiPromptStatusSubmitted
	entry.record.UpdatedAt = b.nowFn().UTC().Format(time.RFC3339Nano)
	settled := cloneUIPromptRecord(entry.record)
	homeDir := entry.homeDir
	var persistList []UIPromptRecord
	shouldPersist := entry.record.Mode == UIPromptModeAnswerLater && homeDir != ""
	if shouldPersist {
		persistList = b.collectDeferredLocked(entry.record.BotID)
	}
	waitCh := entry.waitCh
	b.mu.Unlock()

	if shouldPersist {
		if err := savePendingUIPrompts(homeDir, persistList); err != nil {
			return settled, err
		}
	}
	if waitCh != nil {
		ansCopy := cloneUIPromptAnswer(&answer)
		select {
		case waitCh <- uiPromptWaitSignal{answer: ansCopy, record: settled}:
		default:
		}
	}
	return settled, nil
}

// Decline marks a pending UI prompt as declined with an optional note and clears
// any persisted deferred entry on disk.
func (b *UIPromptBroker) Decline(id, note string) (UIPromptRecord, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return UIPromptRecord{}, fmt.Errorf("%w: id is required", ErrInvalidArgument)
	}
	b.hydrateIfMissing(targetID)

	b.mu.Lock()
	entry, ok := b.pending[targetID]
	if !ok {
		_, resolved := b.resolvedIDs[targetID]
		b.mu.Unlock()
		if resolved {
			return UIPromptRecord{}, ErrUIPromptAlreadyResolved
		}
		return UIPromptRecord{}, fmt.Errorf("%w: %s", ErrUIPromptNotFound, targetID)
	}
	delete(b.pending, targetID)
	b.recordResolvedLocked(targetID)
	entry.record.Status = uiPromptStatusDeclined
	entry.record.UpdatedAt = b.nowFn().UTC().Format(time.RFC3339Nano)
	settled := cloneUIPromptRecord(entry.record)
	homeDir := entry.homeDir
	var persistList []UIPromptRecord
	shouldPersist := entry.record.Mode == UIPromptModeAnswerLater && homeDir != ""
	if shouldPersist {
		persistList = b.collectDeferredLocked(entry.record.BotID)
	}
	waitCh := entry.waitCh
	b.mu.Unlock()

	if shouldPersist {
		if err := savePendingUIPrompts(homeDir, persistList); err != nil {
			return settled, err
		}
	}
	if waitCh != nil {
		ans := &UIPromptAnswer{Declined: true, Note: strings.TrimSpace(note)}
		select {
		case waitCh <- uiPromptWaitSignal{answer: ans, record: settled}:
		default:
		}
	}
	return settled, nil
}

// ReportNotDrawn records client render diagnostics for a pending prompt, caps
// retries at MaxNotDrawnRetries, and wakes any blocked await_answer caller.
func (b *UIPromptBroker) ReportNotDrawn(id string, diagnostics []string) (NotDrawnResult, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return NotDrawnResult{}, fmt.Errorf("%w: id is required", ErrInvalidArgument)
	}
	b.hydrateIfMissing(targetID)
	diags := cleanDiagnostics(diagnostics)

	b.mu.Lock()
	entry, ok := b.pending[targetID]
	if !ok {
		_, resolved := b.resolvedIDs[targetID]
		b.mu.Unlock()
		if resolved {
			return NotDrawnResult{}, ErrUIPromptAlreadyResolved
		}
		return NotDrawnResult{}, fmt.Errorf("%w: %s", ErrUIPromptNotFound, targetID)
	}

	entry.record.NotDrawnCount++
	entry.record.Diagnostics = diags
	entry.record.UpdatedAt = b.nowFn().UTC().Format(time.RFC3339Nano)
	count := entry.record.NotDrawnCount
	canRetry := count <= MaxNotDrawnRetries
	b.recordNotDrawnLocked(targetID, count)

	if entry.record.Mode == UIPromptModeAwaitAnswer || !canRetry {
		entry.record.Status = uiPromptStatusNotDrawn
		delete(b.pending, targetID)
		if !canRetry {
			b.recordResolvedLocked(targetID)
		}
	}
	rec := cloneUIPromptRecord(entry.record)
	homeDir := entry.homeDir
	var persistList []UIPromptRecord
	shouldPersist := entry.record.Mode == UIPromptModeAnswerLater && homeDir != ""
	if shouldPersist {
		persistList = b.collectDeferredLocked(entry.record.BotID)
	}
	waitCh := entry.waitCh
	b.mu.Unlock()

	if shouldPersist {
		if err := savePendingUIPrompts(homeDir, persistList); err != nil {
			return NotDrawnResult{}, err
		}
	}
	if waitCh != nil {
		select {
		case waitCh <- uiPromptWaitSignal{
			notDrawn:    true,
			canRetry:    canRetry,
			diagnostics: diags,
			record:      rec,
		}:
		default:
		}
	}
	res := NotDrawnResult{
		Prompt:        rec,
		CanRetry:      canRetry,
		NotDrawnCount: count,
		MaxRetries:    MaxNotDrawnRetries,
	}
	if !canRetry {
		return res, fmt.Errorf("%w: %s", ErrNotDrawnRetriesExhausted, strings.Join(diags, "; "))
	}
	return res, nil
}

// ListPending returns active pending UI prompts filtered by optional botID and sessionID.
func (b *UIPromptBroker) ListPending(botID, sessionID string) []UIPromptRecord {
	wantBot := strings.TrimSpace(botID)
	wantSess := strings.TrimSpace(sessionID)
	if wantBot != "" {
		b.hydrateBotByID(wantBot)
	} else {
		b.hydrateAllHomes()
	}

	b.mu.Lock()
	var out []UIPromptRecord
	for _, entry := range b.pending {
		if wantBot != "" && entry.record.BotID != wantBot {
			continue
		}
		if wantSess != "" && entry.record.SessionID != wantSess {
			continue
		}
		out = append(out, cloneUIPromptRecord(entry.record))
	}
	b.mu.Unlock()

	sortUIPromptRecords(out)
	return out
}

func (b *UIPromptBroker) hydrateIfMissing(id string) {
	b.mu.Lock()
	_, found := b.pending[id]
	b.mu.Unlock()
	if found {
		return
	}
	b.hydrateAllHomes()
}

func (b *UIPromptBroker) hydrateBotByID(botID string) {
	b.mu.Lock()
	already := b.hydrated[botID]
	knownHome := b.botHomes[botID]
	b.mu.Unlock()
	if already {
		return
	}
	if knownHome == "" && b.opts.ResolveHomeDir != nil {
		knownHome = strings.TrimSpace(b.opts.ResolveHomeDir(botID))
	}
	if knownHome != "" {
		_ = b.hydrateBotHome(botID, knownHome)
	}
}

func (b *UIPromptBroker) hydrateAllHomes() {
	if b.opts.ListHomeDirs == nil {
		return
	}
	for botID, homeDir := range b.opts.ListHomeDirs() {
		id := strings.TrimSpace(botID)
		dir := strings.TrimSpace(homeDir)
		if id != "" && dir != "" {
			_ = b.hydrateBotHome(id, dir)
		}
	}
}

func (b *UIPromptBroker) hydrateBotHome(botID, homeDir string) error {
	b.mu.Lock()
	if b.hydrated[botID] {
		if b.botHomes[botID] == "" {
			b.botHomes[botID] = homeDir
		}
		b.mu.Unlock()
		return nil
	}
	b.mu.Unlock()

	loaded, err := loadPendingUIPrompts(homeDir)
	if err != nil {
		return err
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	b.botHomes[botID] = homeDir
	if b.hydrated[botID] {
		return nil
	}
	b.hydrated[botID] = true
	for _, rec := range loaded {
		if rec.ID == "" {
			continue
		}
		if rec.BotID == "" {
			rec.BotID = botID
		}
		if rec.Mode == "" {
			rec.Mode = UIPromptModeAnswerLater
		}
		if rec.Status == "" {
			rec.Status = uiPromptStatusPending
		}
		if _, exists := b.pending[rec.ID]; exists {
			continue
		}
		if _, resolved := b.resolvedIDs[rec.ID]; resolved {
			continue
		}
		b.pending[rec.ID] = &pendingUIPromptEntry{
			record:  cloneUIPromptRecord(rec),
			homeDir: homeDir,
		}
	}
	return nil
}

func (b *UIPromptBroker) collectDeferredLocked(botID string) []UIPromptRecord {
	var out []UIPromptRecord
	for _, entry := range b.pending {
		if entry.record.BotID == botID && entry.record.Mode == UIPromptModeAnswerLater {
			out = append(out, cloneUIPromptRecord(entry.record))
		}
	}
	sortUIPromptRecords(out)
	return out
}

func (b *UIPromptBroker) recordResolvedLocked(id string) {
	if _, exists := b.resolvedIDs[id]; exists {
		return
	}
	b.resolvedIDs[id] = struct{}{}
	b.resolvedOrder = append(b.resolvedOrder, id)
	for len(b.resolvedOrder) > maxTrackedPromptHistory {
		oldest := b.resolvedOrder[0]
		b.resolvedOrder = b.resolvedOrder[1:]
		delete(b.resolvedIDs, oldest)
	}
}

func (b *UIPromptBroker) recordNotDrawnLocked(id string, count int) {
	if _, exists := b.notDrawnCounts[id]; !exists {
		b.notDrawnOrder = append(b.notDrawnOrder, id)
	}
	b.notDrawnCounts[id] = count
	for len(b.notDrawnOrder) > maxTrackedPromptHistory {
		oldest := b.notDrawnOrder[0]
		b.notDrawnOrder = b.notDrawnOrder[1:]
		delete(b.notDrawnCounts, oldest)
	}
}

func loadPendingUIPrompts(homeDir string) ([]UIPromptRecord, error) {
	path := filepath.Join(homeDir, PendingUIPromptsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []UIPromptRecord
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("bots/control: parse %s: %w", PendingUIPromptsFileName, err)
		}
		return list, nil
	}
	var doc pendingUIPromptsFileDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("bots/control: parse %s: %w", PendingUIPromptsFileName, err)
	}
	return doc.Prompts, nil
}

func savePendingUIPrompts(homeDir string, prompts []UIPromptRecord) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	path := filepath.Join(homeDir, PendingUIPromptsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	if prompts == nil {
		prompts = []UIPromptRecord{}
	}
	doc := pendingUIPromptsFileDoc{
		Version: pendingUIPromptsSchemaVersion,
		Prompts: prompts,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(path, raw, 0o600)
}

func sortUIPromptRecords(items []UIPromptRecord) {
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt < items[j].CreatedAt
		}
		return items[i].ID < items[j].ID
	})
}

func cloneUIPromptRecord(r UIPromptRecord) UIPromptRecord {
	if len(r.Diagnostics) > 0 {
		r.Diagnostics = append([]string(nil), r.Diagnostics...)
	}
	return r
}

func cloneUIPromptAnswer(a *UIPromptAnswer) *UIPromptAnswer {
	if a == nil {
		return nil
	}
	cp := *a
	if len(a.Data) > 0 {
		raw, err := json.Marshal(a.Data)
		if err == nil {
			var cloned map[string]any
			if json.Unmarshal(raw, &cloned) == nil {
				cp.Data = cloned
			}
		}
	}
	return &cp
}

func cleanDiagnostics(diags []string) []string {
	var out []string
	for _, d := range diags {
		if s := strings.TrimSpace(d); s != "" {
			out = append(out, s)
		}
	}
	return out
}

type schemaOption struct {
	Value string
	Label string
}

// BuildOpenUIFromJSONSchema converts an ACP/MCP JSON Schema elicitation object
// into OpenUI Lang 1.0 Form(...) source using standard NeoWarp components.
func BuildOpenUIFromJSONSchema(title string, schema map[string]any) (string, error) {
	if len(schema) == 0 {
		return "", fmt.Errorf("%w: schema is required", ErrInvalidArgument)
	}
	if rootType := extractSchemaPrimaryType(schema["type"]); rootType != "" && rootType != "object" {
		return "", fmt.Errorf("%w: elicitation schema root type must be object, got %q", ErrInvalidArgument, rootType)
	}
	rawProps, ok := schema["properties"].(map[string]any)
	if !ok || len(rawProps) == 0 {
		return "", fmt.Errorf("%w: elicitation schema requires non-empty properties", ErrInvalidArgument)
	}

	requiredSet := extractRequiredSet(schema["required"])
	orderedKeys := orderSchemaProperties(rawProps)

	cardTitle := strings.TrimSpace(title)
	if cardTitle == "" {
		if s, ok := schema["title"].(string); ok && strings.TrimSpace(s) != "" {
			cardTitle = strings.TrimSpace(s)
		} else {
			cardTitle = "Input Required"
		}
	}
	cardSubtitle, _ := schema["description"].(string)
	cardSubtitle = strings.TrimSpace(cardSubtitle)

	usedVars := make(map[string]bool)
	var stmts []string
	var formRefs []string
	emitted := make(map[string]bool, len(orderedKeys))

	for _, key := range orderedKeys {
		if emitted[key] {
			continue
		}
		rawProp, ok := rawProps[key].(map[string]any)
		if !ok {
			continue
		}
		prop := resolveOpenUISchemaNode(schema, rawProp, 0)
		emitted[key] = true

		fieldStmt, ref, needsAutoOther := buildSchemaFieldStmt(
			len(formRefs), key, schema, prop, requiredSet[key], usedVars,
		)
		stmts = append(stmts, fieldStmt)
		formRefs = append(formRefs, ref)

		otherKey := key + "_other"
		if otherRaw, hasOther := rawProps[otherKey]; hasOther && !emitted[otherKey] {
			if otherProp, ok := otherRaw.(map[string]any); ok {
				emitted[otherKey] = true
				otherStmt, otherRef, _ := buildSchemaFieldStmt(
					len(formRefs), otherKey, schema, resolveOpenUISchemaNode(schema, otherProp, 0), requiredSet[otherKey], usedVars,
				)
				stmts = append(stmts, otherStmt)
				formRefs = append(formRefs, otherRef)
			}
		} else if needsAutoOther && !emitted[otherKey] {
			emitted[otherKey] = true
			otherProp := map[string]any{
				"type":        "string",
				"title":       schemaFieldLabel(key, prop) + " (Other)",
				"description": "Specify other...",
			}
			otherStmt, otherRef, _ := buildSchemaFieldStmt(
				len(formRefs), otherKey, schema, otherProp, false, usedVars,
			)
			stmts = append(stmts, otherStmt)
			formRefs = append(formRefs, otherRef)
		}
	}

	if len(formRefs) == 0 {
		return "", fmt.Errorf("%w: elicitation schema contains no valid property objects", ErrInvalidArgument)
	}

	stmts = append(stmts,
		fmt.Sprintf(
			"actions = Buttons([Button(%s, Action([@ToAssistant(%s)]), %s)])",
			strconv.Quote("Submit"),
			strconv.Quote("Submit "+cardTitle),
			strconv.Quote("primary"),
		),
	)
	formRefs = append(formRefs, "actions")
	stmts = append(stmts, fmt.Sprintf("form = Form(%s, [%s])", strconv.Quote("elicitation"), strings.Join(formRefs, ", ")))
	if cardSubtitle != "" {
		stmts = append(stmts, fmt.Sprintf("root = Card(%s, [form], %s)", strconv.Quote(cardTitle), strconv.Quote(cardSubtitle)))
	} else {
		stmts = append(stmts, fmt.Sprintf("root = Card(%s, [form])", strconv.Quote(cardTitle)))
	}
	return strings.Join(stmts, "\n"), nil
}

func buildSchemaFieldStmt(
	index int,
	key string,
	root map[string]any,
	prop map[string]any,
	required bool,
	usedVars map[string]bool,
) (string, string, bool) {
	ref := fmt.Sprintf("field_%d", index)
	varName := uniqueOpenUIVar(key, usedVars)
	label := schemaFieldLabel(key, prop)
	placeholder := schemaStringField(prop, "description")
	if placeholder == "" {
		placeholder = schemaStringField(prop, "placeholder")
	}

	options, hasOtherOpt := extractSchemaOptions(root, prop)
	if len(options) > 0 {
		var itemExprs []string
		for _, opt := range options {
			itemExprs = append(itemExprs, fmt.Sprintf("SelectItem(%s, %s)", strconv.Quote(opt.Value), strconv.Quote(opt.Label)))
		}
		defStr := ""
		if defVal, ok := prop["default"]; ok && defVal != nil {
			if list, isList := defVal.([]any); isList && len(list) > 0 {
				defStr = schemaScalarString(list[0])
			} else {
				defStr = schemaScalarString(defVal)
			}
		} else if required {
			defStr = options[0].Value
		}
		selExpr := fmt.Sprintf(
			"Select(%s, [%s], %s = %s)",
			strconv.Quote(key),
			strings.Join(itemExprs, ", "),
			varName,
			strconv.Quote(defStr),
		)
		stmt := fmt.Sprintf("%s = FormControl(%s, %s)", ref, strconv.Quote(label), selExpr)
		return stmt, ref, hasOtherOpt || schemaAllowOther(prop)
	}

	kind := extractSchemaPrimaryType(prop["type"])
	switch kind {
	case "boolean":
		defBool, _ := prop["default"].(bool)
		stmt := fmt.Sprintf(
			"%s = Checkbox(%s, %s, %s = %t)",
			ref, strconv.Quote(key), strconv.Quote(label), varName, defBool,
		)
		return stmt, ref, false
	case "integer", "number":
		minExpr := formatOptionalSchemaNum(prop["minimum"])
		maxExpr := formatOptionalSchemaNum(prop["maximum"])
		stepExpr := formatOptionalSchemaNum(prop["multipleOf"])
		if stepExpr == "null" && kind == "integer" {
			stepExpr = "1"
		}
		defNum := "0"
		if n, ok := schemaNumber(prop["default"]); ok {
			defNum = formatSchemaNumber(n)
		} else if n, ok := schemaNumber(prop["minimum"]); ok {
			defNum = formatSchemaNumber(n)
		}
		numExpr := fmt.Sprintf(
			"NumberInput(%s, %s, %s, %s, %s = %s, %s)",
			strconv.Quote(key),
			minExpr,
			maxExpr,
			stepExpr,
			varName,
			defNum,
			strconv.Quote(placeholder),
		)
		stmt := fmt.Sprintf("%s = FormControl(%s, %s)", ref, strconv.Quote(label), numExpr)
		return stmt, ref, false
	default:
		defStr := ""
		if defVal, ok := prop["default"]; ok && defVal != nil {
			defStr = schemaScalarString(defVal)
		}
		rules := buildSchemaValidationRules(prop, required)
		var inputExpr string
		if rules != "" {
			inputExpr = fmt.Sprintf(
				"Input(%s, %s, %s = %s, %s)",
				strconv.Quote(key), strconv.Quote(placeholder), varName, strconv.Quote(defStr), rules,
			)
		} else {
			inputExpr = fmt.Sprintf(
				"Input(%s, %s, %s = %s)",
				strconv.Quote(key), strconv.Quote(placeholder), varName, strconv.Quote(defStr),
			)
		}
		stmt := fmt.Sprintf("%s = FormControl(%s, %s)", ref, strconv.Quote(label), inputExpr)
		return stmt, ref, false
	}
}

func extractSchemaOptions(root, prop map[string]any) ([]schemaOption, bool) {
	if extractSchemaPrimaryType(prop["type"]) == "array" {
		if rawItems, ok := prop["items"].(map[string]any); ok {
			items := resolveOpenUISchemaNode(root, rawItems, 0)
			return extractScalarSchemaOptions(items, prop["enumNames"])
		}
	}
	return extractScalarSchemaOptions(prop, prop["enumNames"])
}

func extractScalarSchemaOptions(prop map[string]any, fallbackEnumNames any) ([]schemaOption, bool) {
	if rawOneOf, ok := prop["oneOf"].([]any); ok && len(rawOneOf) > 0 {
		if opts, hasOther := parseConstTitleChoices(rawOneOf); len(opts) > 0 {
			return opts, hasOther
		}
	}
	if rawAnyOf, ok := prop["anyOf"].([]any); ok && len(rawAnyOf) > 0 {
		if opts, hasOther := parseConstTitleChoices(rawAnyOf); len(opts) > 0 {
			return opts, hasOther
		}
	}
	if rawEnum, ok := prop["enum"].([]any); ok && len(rawEnum) > 0 {
		enumNames, _ := prop["enumNames"].([]any)
		if len(enumNames) == 0 {
			enumNames, _ = fallbackEnumNames.([]any)
		}
		var opts []schemaOption
		hasOther := false
		for i, item := range rawEnum {
			if item == nil {
				continue
			}
			val := schemaScalarString(item)
			lbl := val
			if i < len(enumNames) {
				if name, ok := enumNames[i].(string); ok && strings.TrimSpace(name) != "" {
					lbl = strings.TrimSpace(name)
				}
			}
			if isOtherChoiceValue(val) {
				hasOther = true
			}
			opts = append(opts, schemaOption{Value: val, Label: lbl})
		}
		return opts, hasOther
	}
	return nil, false
}

func resolveOpenUISchemaNode(root, node map[string]any, depth int) map[string]any {
	if node == nil || depth > 8 {
		return node
	}
	cur := node
	if ref := schemaStringField(cur, "$ref"); strings.HasPrefix(ref, "#/") {
		if target := lookupOpenUILocalRef(root, ref); target != nil {
			merged := make(map[string]any, len(target)+len(cur))
			for k, v := range target {
				merged[k] = v
			}
			for k, v := range cur {
				if k != "$ref" {
					merged[k] = v
				}
			}
			cur = resolveOpenUISchemaNode(root, merged, depth+1)
		}
	}
	for _, key := range []string{"anyOf", "oneOf"} {
		branches, ok := cur[key].([]any)
		if !ok || len(branches) < 2 {
			continue
		}
		sawNull := false
		var nonNull map[string]any
		nonNullCount := 0
		valid := true
		for _, raw := range branches {
			bm, ok := raw.(map[string]any)
			if !ok {
				valid = false
				break
			}
			if _, hasConst := bm["const"]; hasConst {
				valid = false
				break
			}
			res := resolveOpenUISchemaNode(root, bm, depth+1)
			if t, ok := res["type"].(string); ok && strings.EqualFold(strings.TrimSpace(t), "null") {
				sawNull = true
				continue
			}
			nonNull = res
			nonNullCount++
		}
		if valid && sawNull && nonNullCount == 1 {
			merged := make(map[string]any, len(nonNull)+len(cur))
			for k, v := range nonNull {
				merged[k] = v
			}
			for k, v := range cur {
				if k != key {
					merged[k] = v
				}
			}
			return resolveOpenUISchemaNode(root, merged, depth+1)
		}
	}
	return cur
}

func lookupOpenUILocalRef(root map[string]any, ref string) map[string]any {
	if root == nil || !strings.HasPrefix(ref, "#/") {
		return nil
	}
	var cur any = root
	for _, seg := range strings.Split(ref[2:], "/") {
		seg = strings.ReplaceAll(strings.ReplaceAll(seg, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[seg]
	}
	out, _ := cur.(map[string]any)
	return out
}

func parseConstTitleChoices(branches []any) ([]schemaOption, bool) {
	var opts []schemaOption
	hasOther := false
	for _, raw := range branches {
		branch, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		constVal, hasConst := branch["const"]
		if !hasConst || constVal == nil {
			continue
		}
		val := schemaScalarString(constVal)
		lbl := schemaStringField(branch, "title")
		if lbl == "" {
			lbl = schemaStringField(branch, "description")
		}
		if lbl == "" {
			lbl = val
		}
		if isOtherChoiceValue(val) {
			hasOther = true
		}
		opts = append(opts, schemaOption{Value: val, Label: lbl})
	}
	return opts, hasOther
}

func buildSchemaValidationRules(prop map[string]any, required bool) string {
	var entries []string
	if required {
		entries = append(entries, "required: true")
	}
	if n, ok := schemaNumber(prop["minLength"]); ok {
		entries = append(entries, "minLength: "+formatSchemaNumber(n))
	}
	if n, ok := schemaNumber(prop["maxLength"]); ok {
		entries = append(entries, "maxLength: "+formatSchemaNumber(n))
	}
	if pat := schemaStringField(prop, "pattern"); pat != "" {
		entries = append(entries, "pattern: "+strconv.Quote(pat))
	}
	switch strings.ToLower(schemaStringField(prop, "format")) {
	case "email":
		entries = append(entries, "email: true")
	case "uri", "url":
		entries = append(entries, "url: true")
	}
	if len(entries) == 0 {
		return ""
	}
	return "{" + strings.Join(entries, ", ") + "}"
}

func orderSchemaProperties(rawProps map[string]any) []string {
	keys := make([]string, 0, len(rawProps))
	for k := range rawProps {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return compareNaturalSchemaKeys(keys[i], keys[j]) < 0 })
	var ordered []string
	for _, k := range keys {
		if strings.HasSuffix(k, "_other") {
			base := strings.TrimSuffix(k, "_other")
			if _, hasBase := rawProps[base]; hasBase {
				continue
			}
		}
		ordered = append(ordered, k)
		otherKey := k + "_other"
		if _, hasOther := rawProps[otherKey]; hasOther {
			ordered = append(ordered, otherKey)
		}
	}
	return ordered
}

func compareNaturalSchemaKeys(a, b string) int {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		da := a[ia] >= '0' && a[ia] <= '9'
		db := b[ib] >= '0' && b[ib] <= '9'
		if da && db {
			ea, eb := ia, ib
			for ea < len(a) && a[ea] >= '0' && a[ea] <= '9' {
				ea++
			}
			for eb < len(b) && b[eb] >= '0' && b[eb] <= '9' {
				eb++
			}
			na := strings.TrimLeft(a[ia:ea], "0")
			nb := strings.TrimLeft(b[ib:eb], "0")
			if len(na) != len(nb) {
				if len(na) < len(nb) {
					return -1
				}
				return 1
			}
			if na != nb {
				if na < nb {
					return -1
				}
				return 1
			}
			if (ea - ia) != (eb - ib) {
				if (ea - ia) < (eb - ib) {
					return -1
				}
				return 1
			}
			ia, ib = ea, eb
			continue
		}
		if a[ia] != b[ib] {
			if a[ia] < b[ib] {
				return -1
			}
			return 1
		}
		ia++
		ib++
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func extractRequiredSet(raw any) map[string]bool {
	out := make(map[string]bool)
	switch list := raw.(type) {
	case []any:
		for _, item := range list {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out[s] = true
			}
		}
	case []string:
		for _, s := range list {
			if strings.TrimSpace(s) != "" {
				out[s] = true
			}
		}
	}
	return out
}

func extractSchemaPrimaryType(raw any) string {
	switch t := raw.(type) {
	case string:
		return strings.ToLower(strings.TrimSpace(t))
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok {
				norm := strings.ToLower(strings.TrimSpace(s))
				if norm != "" && norm != "null" {
					return norm
				}
			}
		}
	}
	return ""
}

func schemaFieldLabel(key string, prop map[string]any) string {
	if t := schemaStringField(prop, "title"); t != "" {
		return t
	}
	return key
}

func schemaStringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func schemaAllowOther(prop map[string]any) bool {
	if b, ok := prop["x-allow-other"].(bool); ok && b {
		return true
	}
	if b, ok := prop["allowOther"].(bool); ok && b {
		return true
	}
	return false
}

func isOtherChoiceValue(v string) bool {
	low := strings.ToLower(strings.TrimSpace(v))
	return low == "other" || low == "__other__"
}

func schemaScalarString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return formatSchemaNumber(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case bool:
		return strconv.FormatBool(x)
	default:
		raw, err := json.Marshal(x)
		if err != nil {
			return fmt.Sprint(x)
		}
		return string(raw)
	}
}

func schemaNumber(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
	}
	return 0, false
}

func formatOptionalSchemaNum(v any) string {
	n, ok := schemaNumber(v)
	if !ok {
		return "null"
	}
	return formatSchemaNumber(n)
}

func formatSchemaNumber(n float64) string {
	if math.Trunc(n) == n && math.Abs(n) < 1e15 {
		return strconv.FormatInt(int64(n), 10)
	}
	return strconv.FormatFloat(n, 'f', -1, 64)
}

func uniqueOpenUIVar(key string, used map[string]bool) string {
	var b strings.Builder
	for i, r := range key {
		isAlpha := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isAlpha {
			b.WriteByte('f')
			b.WriteByte('_')
		}
		if isAlpha || isDigit {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	base := b.String()
	if base == "" {
		base = "field"
	}
	cand := "$" + base
	for suffix := 2; used[cand]; suffix++ {
		cand = fmt.Sprintf("$%s_%d", base, suffix)
	}
	used[cand] = true
	return cand
}
