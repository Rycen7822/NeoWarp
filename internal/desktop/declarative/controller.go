package declarative

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/desktop/kit"
	"github.com/Rycen7822/NeoWarp/internal/desktop/theme"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
)

// HostCallbacks wires user-initiated actions, pagination requests, artifact
// opening, draft commits, and crash/timeout recovery controls back to the host.
type HostCallbacks struct {
	OnAction       func(action viewsv1.ViewAction)
	OnPageRequest  func(viewID string, req viewsv1.PageRequest)
	OnOpenArtifact func(viewID string, artifact viewsv1.ArtifactSpec)
	OnRetry        func(viewID string)
	OnForceStop    func(viewID string)
	OnFormSubmit   func(viewID, formID string, values map[string]string)
	OnEditorCommit func(viewID, path, content string)
	OnMarkdownLink func(viewID, url string)
}

// TextSelection captures Go-owned cursor/selection offsets inside a Form field.
type TextSelection struct {
	Start int
	End   int
}

// PendingRemoteUpdate records an incoming valid-revision plugin patch that was
// blocked from clobbering Go-owned local drafts in Form or Editor. It stays
// staged until the user commits, keeps the local draft, or accepts the remote
// update.
type PendingRemoteUpdate struct {
	Patch       viewsv1.ViewPatch
	DirtyFields []string
	Reason      string
}

type formLocalState struct {
	textSignals  map[string]*ui.Signal[string]
	boolSignals  map[string]*ui.Signal[bool]
	baseValues   map[string]string
	dirtyFields  map[string]bool
	focusedField string
	selections   map[string]TextSelection
}

func newFormLocalState() *formLocalState {
	return &formLocalState{
		textSignals: make(map[string]*ui.Signal[string]),
		boolSignals: make(map[string]*ui.Signal[bool]),
		baseValues:  make(map[string]string),
		dirtyFields: make(map[string]bool),
		selections:  make(map[string]TextSelection),
	}
}

type editorLocalState struct {
	state       *editor.State
	baseContent string
	dirty       bool
	focused     bool
	path        string
	language    string
}

// ViewController owns the reactive state, last known valid snapshot, Go-local
// draft state, independent streaming buffer, and crash/timeout fallback
// controls for one declarative view instance.
type ViewController struct {
	mu    sync.RWMutex
	sigMu sync.Mutex

	tokens    kit.Tokens
	callbacks HostCallbacks

	hasSnapshot bool
	envelope    viewsv1.ViewEnvelope
	spec        any

	status   viewsv1.ViewStatus
	fallback viewsv1.FallbackControls

	formLocal    *formLocalState
	editorLocal  *editorLocalState
	diffState    *editor.DiffState
	diffSource   string
	treeExpanded map[string]bool
	pending      *PendingRemoteUpdate

	stream *MarkdownStreamBuffer

	retryCount     int
	forceStopCount int
	stopped        bool

	tick       uint64
	renderTick *ui.Signal[uint64]
}

// NewViewController constructs a ViewController initialized with resolved
// semantic tokens and host callbacks.
func NewViewController(tokens kit.Tokens, callbacks HostCallbacks) *ViewController {
	t := resolveDefaultTokens(tokens)
	return &ViewController{
		tokens:       t,
		callbacks:    callbacks,
		status:       viewsv1.StatusReady,
		fallback:     viewsv1.FallbackControls{Status: viewsv1.StatusReady},
		treeExpanded: make(map[string]bool),
		tick:         1,
		renderTick:   ui.NewSignal[uint64](1),
	}
}

func resolveDefaultTokens(tokens kit.Tokens) kit.Tokens {
	if tokens.Palette.Raw.Background.A == 0 && tokens.Palette.TextMain.A == 0 {
		return kit.TokensFromTheme(theme.Default(), tokens.UIFont, tokens.TerminalFont)
	}
	return kit.ResolveTokens(tokens)
}

func (c *ViewController) bumpTickLocked() uint64 {
	c.tick++
	return c.tick
}

func (c *ViewController) publishTick(next uint64) {
	c.sigMu.Lock()
	c.renderTick.Set(next)
	c.sigMu.Unlock()
}

func (c *ViewController) publishUpdates(next uint64, updates []func()) {
	c.sigMu.Lock()
	for _, fn := range updates {
		fn()
	}
	c.renderTick.Set(next)
	c.sigMu.Unlock()
}

// DecodeEnvelopeJSON decodes a ViewEnvelope with unknown-field tolerance
// (forward compatibility) and validates envelope invariants.
func DecodeEnvelopeJSON(raw []byte) (viewsv1.ViewEnvelope, error) {
	var env viewsv1.ViewEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return viewsv1.ViewEnvelope{}, fmt.Errorf("%w: %v", viewsv1.ErrInvalidEnvelope, err)
	}
	if err := env.Validate(); err != nil {
		return viewsv1.ViewEnvelope{}, err
	}
	return env, nil
}

// DecodePatchJSON decodes a ViewPatch with unknown-field tolerance.
func DecodePatchJSON(raw []byte) (viewsv1.ViewPatch, error) {
	var patch viewsv1.ViewPatch
	if err := json.Unmarshal(raw, &patch); err != nil {
		return viewsv1.ViewPatch{}, fmt.Errorf("%w: %v", viewsv1.ErrInvalidEnvelope, err)
	}
	return patch, nil
}

// DecodeStreamChunkJSON decodes a StreamChunk with unknown-field tolerance and
// validates per-chunk structural invariants.
func DecodeStreamChunkJSON(raw []byte) (viewsv1.StreamChunk, error) {
	var chunk viewsv1.StreamChunk
	if err := json.Unmarshal(raw, &chunk); err != nil {
		return viewsv1.StreamChunk{}, fmt.Errorf("%w: %v", viewsv1.ErrInvalidStreamChunk, err)
	}
	if err := chunk.Validate(); err != nil {
		return viewsv1.StreamChunk{}, err
	}
	return chunk, nil
}

// DecodeViewSpec decodes a view payload for kind with unknown-field tolerance
// and validates kind-specific invariants (e.g., ChartSpec bounds).
func DecodeViewSpec(kind viewsv1.ViewKind, payload json.RawMessage) (any, error) {
	if !kind.Valid() {
		return nil, fmt.Errorf("%w: %q", viewsv1.ErrInvalidViewKind, kind)
	}
	if len(payload) == 0 {
		return nil, fmt.Errorf("%w: empty payload for %q", ErrUnsupportedSpec, kind)
	}
	switch kind {
	case viewsv1.KindTree:
		var spec viewsv1.TreeSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode TreeSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindTable:
		var spec viewsv1.TableSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode TableSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindForm:
		var spec viewsv1.FormSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode FormSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindMarkdown:
		var spec viewsv1.MarkdownSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode MarkdownSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindDiff:
		var spec viewsv1.DiffSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode DiffSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindEditor:
		var spec viewsv1.EditorSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode EditorSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	case viewsv1.KindChart:
		var spec viewsv1.ChartSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode ChartSpec: %v", ErrUnsupportedSpec, err)
		}
		if err := spec.Validate(); err != nil {
			return nil, err
		}
		return spec, nil
	case viewsv1.KindArtifact:
		var spec viewsv1.ArtifactSpec
		if err := json.Unmarshal(payload, &spec); err != nil {
			return nil, fmt.Errorf("%w: decode ArtifactSpec: %v", ErrUnsupportedSpec, err)
		}
		return spec, nil
	default:
		return nil, fmt.Errorf("%w: %q", viewsv1.ErrInvalidViewKind, kind)
	}
}

// Tokens returns the resolved semantic design tokens.
func (c *ViewController) Tokens() kit.Tokens {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.tokens
}

// SetTokens updates the theme/font tokens and re-themes mounted editor/diff
// states without losing Go-owned drafts or selections.
func (c *ViewController) SetTokens(tokens kit.Tokens) {
	c.mu.Lock()
	c.tokens = resolveDefaultTokens(tokens)
	if c.editorLocal != nil && c.editorLocal.state != nil {
		applyEditorTheme(c.editorLocal.state, c.tokens)
	}
	if c.diffState != nil {
		applyDiffTheme(c.diffState, c.tokens)
	}
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
}

// ApplyEnvelopeJSON decodes a full ViewEnvelope JSON payload (ignoring unknown
// fields) and applies it to the controller.
func (c *ViewController) ApplyEnvelopeJSON(raw []byte) error {
	env, err := DecodeEnvelopeJSON(raw)
	if err != nil {
		return err
	}
	return c.ApplyEnvelope(env)
}

// ApplyEnvelope installs a complete validated snapshot as the controller's
// current (and last known valid) snapshot, clearing any prior degraded/frozen
// status. If the same Form or Editor view currently has an active Go-owned
// local draft, ApplyEnvelope preserves the local draft rather than clobbering
// it and stages the incoming snapshot as a pending update.
func (c *ViewController) ApplyEnvelope(env viewsv1.ViewEnvelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	spec, err := DecodeViewSpec(env.Kind, env.Payload)
	if err != nil {
		return err
	}

	c.mu.Lock()
	sameView := c.hasSnapshot && c.envelope.ViewID == env.ViewID && c.envelope.Kind == env.Kind
	if sameView && env.Kind.OwnsLocalDraft() {
		draft := c.draftStateLocked()
		if err := viewsv1.CheckDraftProtection(env.Kind, env.Payload, draft); err != nil {
			dirty := conflictingFields(env.Kind, spec, draft)
			title := env.Title
			c.pending = &PendingRemoteUpdate{
				Patch: viewsv1.ViewPatch{
					APIVersion:   env.APIVersion,
					ViewID:       env.ViewID,
					Kind:         env.Kind,
					BaseRevision: c.envelope.Revision,
					Revision:     env.Revision,
					Title:        &title,
					Payload:      append(json.RawMessage(nil), env.Payload...),
				},
				DirtyFields: dirty,
				Reason:      err.Error(),
			}
			next := c.bumpTickLocked()
			c.mu.Unlock()
			c.publishTick(next)
			return &DraftConflictError{
				ViewID:        env.ViewID,
				Kind:          env.Kind,
				DirtyFields:   dirty,
				PatchRevision: env.Revision,
			}
		}
	}

	envCopy := env
	envCopy.Payload = append(json.RawMessage(nil), env.Payload...)
	c.hasSnapshot = true
	c.envelope = envCopy
	c.spec = spec
	c.status = viewsv1.StatusReady
	c.fallback = viewsv1.FallbackControls{Status: viewsv1.StatusReady}
	c.stopped = false
	c.pending = nil

	updates, err := c.syncKindStateLocked(envCopy.Kind, spec, !sameView)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishUpdates(next, updates)
	return nil
}

// ApplyPatchJSON decodes a ViewPatch JSON payload (ignoring unknown fields) and
// applies it with optimistic baseRevision locking and Go-local draft protection.
func (c *ViewController) ApplyPatchJSON(raw []byte) error {
	patch, err := DecodePatchJSON(raw)
	if err != nil {
		return err
	}
	return c.ApplyPatch(patch)
}

// ApplyPatch enforces optimistic concurrency (baseRevision == currentRevision)
// and Go-local draft protection for Form and Editor views.
//
// Any validation or revision conflict leaves view state completely untouched.
// When a valid-revision patch attempts to overwrite a dirty Form field or
// active Editor draft, local values/focus/selection are preserved untouched,
// the patch is staged as PendingRemoteUpdate, and *DraftConflictError (wrapping
// ErrDraftConflict and viewsv1.ErrDraftProtected) is returned.
func (c *ViewController) ApplyPatch(patch viewsv1.ViewPatch) error {
	c.mu.Lock()
	if !c.hasSnapshot {
		c.mu.Unlock()
		return fmt.Errorf("%w: no active snapshot", viewsv1.ErrInvalidEnvelope)
	}
	if c.isFrozenLocked() {
		c.mu.Unlock()
		return fmt.Errorf("%w: status=%s", ErrViewFrozen, c.status)
	}
	if patch.APIVersion != viewsv1.APIVersion {
		c.mu.Unlock()
		return fmt.Errorf(
			"%w: apiVersion=%q, want %q",
			viewsv1.ErrInvalidEnvelope, patch.APIVersion, viewsv1.APIVersion,
		)
	}
	if patch.ViewID == "" || patch.ViewID != c.envelope.ViewID {
		c.mu.Unlock()
		return fmt.Errorf(
			"%w: viewId %q does not match %q",
			viewsv1.ErrInvalidEnvelope, patch.ViewID, c.envelope.ViewID,
		)
	}
	if !patch.Kind.Valid() || patch.Kind != c.envelope.Kind {
		c.mu.Unlock()
		return fmt.Errorf(
			"%w: patch kind %q != current %q",
			viewsv1.ErrInvalidViewKind, patch.Kind, c.envelope.Kind,
		)
	}
	if patch.BaseRevision != c.envelope.Revision {
		revErr := &RevisionConflictError{
			ViewID:          c.envelope.ViewID,
			BaseRevision:    patch.BaseRevision,
			CurrentRevision: c.envelope.Revision,
			PatchRevision:   patch.Revision,
		}
		c.mu.Unlock()
		return revErr
	}
	if patch.Revision != patch.BaseRevision+1 {
		c.mu.Unlock()
		return fmt.Errorf(
			"%w: revision=%d, want %d",
			viewsv1.ErrInvalidRevision, patch.Revision, patch.BaseRevision+1,
		)
	}

	spec, err := DecodeViewSpec(patch.Kind, patch.Payload)
	if err != nil {
		c.mu.Unlock()
		return err
	}

	draft := c.draftStateLocked()
	if err := viewsv1.CheckDraftProtection(patch.Kind, patch.Payload, draft); err != nil {
		dirty := conflictingFields(patch.Kind, spec, draft)
		patchCopy := patch
		patchCopy.Payload = append(json.RawMessage(nil), patch.Payload...)
		c.pending = &PendingRemoteUpdate{
			Patch:       patchCopy,
			DirtyFields: dirty,
			Reason:      err.Error(),
		}
		next := c.bumpTickLocked()
		c.mu.Unlock()
		c.publishTick(next)
		return &DraftConflictError{
			ViewID:        c.envelope.ViewID,
			Kind:          patch.Kind,
			DirtyFields:   dirty,
			PatchRevision: patch.Revision,
		}
	}

	nextEnv, err := viewsv1.ApplyPatch(c.envelope, patch, draft)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	c.envelope = nextEnv
	c.spec = spec
	c.pending = nil
	updates, err := c.syncKindStateLocked(nextEnv.Kind, spec, false)
	if err != nil {
		c.mu.Unlock()
		return err
	}
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishUpdates(next, updates)
	return nil
}

// AppendStreamChunkJSON decodes a StreamChunk JSON payload (ignoring unknown
// fields) and appends it to the active Markdown stream channel.
func (c *ViewController) AppendStreamChunkJSON(raw []byte) error {
	chunk, err := DecodeStreamChunkJSON(raw)
	if err != nil {
		return err
	}
	return c.AppendStreamChunk(chunk)
}

// AppendStreamChunk feeds an incremental chunk into the view's independent
// append-only streaming channel without requiring or mutating baseRevision.
func (c *ViewController) AppendStreamChunk(chunk viewsv1.StreamChunk) error {
	if err := chunk.Validate(); err != nil {
		return err
	}
	c.mu.Lock()
	if !c.hasSnapshot {
		c.mu.Unlock()
		return fmt.Errorf("%w: no active snapshot for stream", viewsv1.ErrInvalidStreamChunk)
	}
	if c.isFrozenLocked() {
		c.mu.Unlock()
		return fmt.Errorf("%w: status=%s", ErrViewFrozen, c.status)
	}
	if c.envelope.Kind != viewsv1.KindMarkdown {
		c.mu.Unlock()
		return fmt.Errorf(
			"%w: stream chunks require KindMarkdown, got %q",
			viewsv1.ErrInvalidStreamChunk, c.envelope.Kind,
		)
	}
	mdSpec, _ := c.spec.(viewsv1.MarkdownSpec)
	var attachTick uint64
	if c.stream == nil {
		streamID := mdSpec.StreamID
		if streamID == "" {
			streamID = chunk.StreamID
		}
		buf, err := NewMarkdownStreamBuffer(
			streamID,
			chunk.Kind,
			viewsv1.DefaultStreamMaxBytes,
			mdSpec.MaxParagraphBytes,
		)
		if err != nil {
			c.mu.Unlock()
			return err
		}
		c.stream = buf
		attachTick = c.bumpTickLocked()
	}
	buf := c.stream
	c.mu.Unlock()

	err := buf.AppendChunk(chunk)
	if attachTick > 0 {
		c.publishTick(attachTick)
	}
	return err
}

// MarkTimedOut transitions the controller to StatusTimedOut, freezing the last
// known valid static snapshot under a degraded banner with Retry and ForceStop.
func (c *ViewController) MarkTimedOut(reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "Plugin view timed out; showing last known valid snapshot"
	}
	c.setDegradedState(viewsv1.StatusTimedOut, reason, true, true)
}

// MarkCrashed transitions the controller to StatusCrashed, freezing the last
// known valid static snapshot under a degraded banner with Retry and ForceStop.
func (c *ViewController) MarkCrashed(reason string) {
	if strings.TrimSpace(reason) == "" {
		reason = "Plugin process crashed; showing last known valid snapshot"
	}
	c.setDegradedState(viewsv1.StatusCrashed, reason, true, true)
}

// MarkDegraded marks the view degraded while preserving the last valid snapshot.
func (c *ViewController) MarkDegraded(reason string, canRetry, canForceStop bool) {
	if strings.TrimSpace(reason) == "" {
		reason = "Plugin view degraded; showing last known valid snapshot"
	}
	c.setDegradedState(viewsv1.StatusDegraded, reason, canRetry, canForceStop)
}

func (c *ViewController) setDegradedState(
	status viewsv1.ViewStatus,
	reason string,
	canRetry bool,
	canForceStop bool,
) {
	c.mu.Lock()
	c.status = status
	c.fallback = viewsv1.FallbackControls{
		Status:       status,
		CanRetry:     canRetry,
		CanForceStop: canForceStop,
		Reason:       reason,
	}
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
}

// Recover unfreezes a degraded/crashed/timed-out controller by applying a fresh
// valid ViewEnvelope snapshot.
func (c *ViewController) Recover(env viewsv1.ViewEnvelope) error {
	return c.ApplyEnvelope(env)
}

// TriggerRetry invokes the configured OnRetry callback for the active view.
func (c *ViewController) TriggerRetry() {
	c.mu.Lock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnRetry
	c.retryCount++
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
	if cb != nil {
		cb(viewID)
	}
}

// TriggerForceStop invokes the configured OnForceStop callback and marks the
// plugin backing this view as explicitly stopped.
func (c *ViewController) TriggerForceStop() {
	c.mu.Lock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnForceStop
	c.forceStopCount++
	c.stopped = true
	c.fallback.CanForceStop = false
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
	if cb != nil {
		cb(viewID)
	}
}

// TriggerAction emits a user-initiated ViewAction to the host callback.
func (c *ViewController) TriggerAction(actionID string, payload any) {
	if strings.TrimSpace(actionID) == "" {
		return
	}
	c.mu.RLock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnAction
	frozen := c.isFrozenLocked()
	c.mu.RUnlock()
	if frozen || cb == nil {
		return
	}
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			raw = b
		}
	}
	cb(viewsv1.ViewAction{
		ViewID:   viewID,
		ActionID: actionID,
		Payload:  raw,
	})
}

// RequestPage emits a clamped pagination request to the host callback.
func (c *ViewController) RequestPage(req viewsv1.PageRequest) {
	c.mu.RLock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnPageRequest
	frozen := c.isFrozenLocked()
	c.mu.RUnlock()
	if frozen || cb == nil {
		return
	}
	if req.Offset < 0 {
		req.Offset = 0
	}
	if req.Limit <= 0 {
		req.Limit = viewsv1.DefaultTablePageLimit
	} else if req.Limit > viewsv1.MaxTablePageLimit {
		req.Limit = viewsv1.MaxTablePageLimit
	}
	cb(viewID, req)
}

// OpenArtifact invokes the safe artifact open hook when configured.
func (c *ViewController) OpenArtifact(spec viewsv1.ArtifactSpec) {
	c.mu.RLock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnOpenArtifact
	c.mu.RUnlock()
	if cb != nil {
		cb(viewID, spec)
	}
}

// SetFormFieldDraft updates a Go-owned Form field draft value and marks the
// field dirty so asynchronous plugin patches cannot overwrite it.
func (c *ViewController) SetFormFieldDraft(fieldID, value string) {
	c.mu.Lock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	sig, ok := c.formLocal.textSignals[fieldID]
	if !ok {
		sig = ui.NewSignal(value)
		c.formLocal.textSignals[fieldID] = sig
	}
	c.formLocal.dirtyFields[fieldID] = value != c.formLocal.baseValues[fieldID]
	next := c.bumpTickLocked()
	c.mu.Unlock()

	c.sigMu.Lock()
	sig.Set(value)
	c.renderTick.Set(next)
	c.sigMu.Unlock()
}

// SetFormBoolDraft updates a Go-owned boolean Form field draft value.
func (c *ViewController) SetFormBoolDraft(fieldID string, value bool) {
	c.mu.Lock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	sig, ok := c.formLocal.boolSignals[fieldID]
	if !ok {
		sig = ui.NewSignal(value)
		c.formLocal.boolSignals[fieldID] = sig
	}
	strVal := strconv.FormatBool(value)
	c.formLocal.dirtyFields[fieldID] = strVal != c.formLocal.baseValues[fieldID]
	next := c.bumpTickLocked()
	c.mu.Unlock()

	c.sigMu.Lock()
	sig.Set(value)
	c.renderTick.Set(next)
	c.sigMu.Unlock()
}

// SetFormFocus records which Form field currently holds Go-owned keyboard focus.
func (c *ViewController) SetFormFocus(fieldID string) {
	c.mu.Lock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	c.formLocal.focusedField = fieldID
	c.mu.Unlock()
}

// FormFocus returns the Go-owned focused Form field ID.
func (c *ViewController) FormFocus() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.formLocal == nil {
		return ""
	}
	return c.formLocal.focusedField
}

// SetFormSelection records Go-owned cursor/selection offsets for a Form field.
func (c *ViewController) SetFormSelection(fieldID string, start, end int) {
	c.mu.Lock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	c.formLocal.selections[fieldID] = TextSelection{Start: start, End: end}
	c.mu.Unlock()
}

// FormSelection returns the Go-owned cursor/selection offsets for a Form field.
func (c *ViewController) FormSelection(fieldID string) TextSelection {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.formLocal == nil {
		return TextSelection{}
	}
	return c.formLocal.selections[fieldID]
}

// FormFieldValue returns the current Go-owned string value for fieldID.
func (c *ViewController) FormFieldValue(fieldID string) string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.formLocal == nil {
		return ""
	}
	if sig, ok := c.formLocal.textSignals[fieldID]; ok {
		return sig.Peek()
	}
	if bsig, ok := c.formLocal.boolSignals[fieldID]; ok {
		return strconv.FormatBool(bsig.Peek())
	}
	return c.formLocal.baseValues[fieldID]
}

// FormValues returns a snapshot of all current Go-owned Form field values.
func (c *ViewController) FormValues() map[string]string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make(map[string]string)
	if c.formLocal == nil {
		return out
	}
	for id, base := range c.formLocal.baseValues {
		out[id] = base
	}
	for id, sig := range c.formLocal.textSignals {
		out[id] = sig.Peek()
	}
	for id, sig := range c.formLocal.boolSignals {
		out[id] = strconv.FormatBool(sig.Peek())
	}
	return out
}

// SubmitForm commits the current Go-owned Form values, invokes OnFormSubmit and
// OnAction (if SubmitActionID is configured), and clears dirty draft state.
func (c *ViewController) SubmitForm() {
	c.mu.Lock()
	if c.isFrozenLocked() || c.envelope.Kind != viewsv1.KindForm {
		c.mu.Unlock()
		return
	}
	spec, _ := c.spec.(viewsv1.FormSpec)
	values := make(map[string]string, len(spec.Fields))
	if c.formLocal != nil {
		for _, f := range spec.Fields {
			var v string
			if f.Kind == viewsv1.FieldBoolean {
				if sig, ok := c.formLocal.boolSignals[f.ID]; ok {
					v = strconv.FormatBool(sig.Peek())
				} else {
					v = c.formLocal.baseValues[f.ID]
				}
			} else if sig, ok := c.formLocal.textSignals[f.ID]; ok {
				v = sig.Peek()
			} else {
				v = c.formLocal.baseValues[f.ID]
			}
			values[f.ID] = v
			c.formLocal.baseValues[f.ID] = v
			delete(c.formLocal.dirtyFields, f.ID)
		}
	}
	c.pending = nil
	viewID := c.envelope.ViewID
	onSubmit := c.callbacks.OnFormSubmit
	onAction := c.callbacks.OnAction
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)

	if onSubmit != nil {
		onSubmit(viewID, spec.FormID, values)
	}
	if onAction != nil && strings.TrimSpace(spec.SubmitActionID) != "" {
		raw, _ := json.Marshal(values)
		onAction(viewsv1.ViewAction{
			ViewID:   viewID,
			ActionID: spec.SubmitActionID,
			Payload:  raw,
		})
	}
}

// SetEditorDraft replaces the Go-owned local Editor buffer content and marks
// the editor draft active/dirty.
func (c *ViewController) SetEditorDraft(content string) {
	c.mu.Lock()
	if c.editorLocal == nil {
		c.editorLocal = c.newEditorLocalLocked("", "", false)
	}
	buf := c.editorLocal.state.Buffer
	buf.Edit(editor.Edit{Start: 0, End: buf.Len(), Text: content})
	c.editorLocal.dirty = content != c.editorLocal.baseContent
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
}

// EditorContent returns the current Go-owned Editor buffer text.
func (c *ViewController) EditorContent() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.editorLocal == nil || c.editorLocal.state == nil || c.editorLocal.state.Buffer == nil {
		return ""
	}
	return c.editorLocal.state.Buffer.String()
}

// EditorState returns the persistent Go-owned *editor.State for KindEditor.
func (c *ViewController) EditorState() *editor.State {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.editorLocal == nil {
		return nil
	}
	return c.editorLocal.state
}

// SetEditorFocus records Go-owned focus state on the Editor view.
func (c *ViewController) SetEditorFocus(focused bool) {
	c.mu.Lock()
	if c.editorLocal != nil {
		c.editorLocal.focused = focused
	}
	c.mu.Unlock()
}

// EditorFocused reports whether the Editor view holds Go-owned focus.
func (c *ViewController) EditorFocused() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.editorLocal != nil && c.editorLocal.focused
}

// SetEditorSelection updates Go-owned caret/selection offsets in the Editor.
func (c *ViewController) SetEditorSelection(anchor, head int) {
	c.mu.Lock()
	var st *editor.State
	if c.editorLocal != nil {
		st = c.editorLocal.state
	}
	c.mu.Unlock()
	if st != nil {
		st.Select(anchor, head)
	}
}

// EditorSelection returns the Go-owned primary caret/selection in the Editor.
func (c *ViewController) EditorSelection() editor.Selection {
	c.mu.RLock()
	var st *editor.State
	if c.editorLocal != nil {
		st = c.editorLocal.state
	}
	c.mu.RUnlock()
	if st == nil {
		return editor.Selection{}
	}
	return st.Selection()
}

// CommitEditorDraft commits the active Go-owned Editor buffer content, invokes
// OnEditorCommit, and clears dirty/pending draft conflict flags.
func (c *ViewController) CommitEditorDraft() {
	c.mu.Lock()
	if c.isFrozenLocked() || c.envelope.Kind != viewsv1.KindEditor || c.editorLocal == nil {
		c.mu.Unlock()
		return
	}
	content := c.editorLocal.state.Buffer.String()
	c.editorLocal.baseContent = content
	c.editorLocal.dirty = false
	c.pending = nil
	viewID := c.envelope.ViewID
	path := c.editorLocal.path
	cb := c.callbacks.OnEditorCommit
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
	if cb != nil {
		cb(viewID, path, content)
	}
}

// DiscardDraft resets any uncommitted local Form or Editor edits back to the
// last committed remote snapshot values and clears any pending conflict banner.
func (c *ViewController) DiscardDraft() {
	c.mu.Lock()
	var textResets []func()
	if c.formLocal != nil {
		for id, sig := range c.formLocal.textSignals {
			base := c.formLocal.baseValues[id]
			sRef := sig
			textResets = append(textResets, func() { sRef.Set(base) })
		}
		for id, sig := range c.formLocal.boolSignals {
			base := parseBoolString(c.formLocal.baseValues[id])
			sRef := sig
			textResets = append(textResets, func() { sRef.Set(base) })
		}
		clear(c.formLocal.dirtyFields)
	}
	if c.editorLocal != nil && c.editorLocal.state != nil && c.editorLocal.state.Buffer != nil {
		buf := c.editorLocal.state.Buffer
		buf.Reset(c.editorLocal.baseContent)
		c.editorLocal.dirty = false
	}
	c.pending = nil
	next := c.bumpTickLocked()
	c.mu.Unlock()

	c.sigMu.Lock()
	for _, fn := range textResets {
		fn()
	}
	c.renderTick.Set(next)
	c.sigMu.Unlock()
}

// KeepLocalDraft dismisses a staged pending remote conflict banner while
// keeping all Go-owned local draft values intact.
func (c *ViewController) KeepLocalDraft() {
	c.mu.Lock()
	c.pending = nil
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
}

// AcceptPendingRemoteUpdate discards local dirty draft values and applies the
// staged pending remote update cleanly.
func (c *ViewController) AcceptPendingRemoteUpdate() error {
	c.mu.Lock()
	if c.pending == nil {
		c.mu.Unlock()
		return nil
	}
	pending := c.pending
	c.mu.Unlock()

	c.DiscardDraft()

	// If the pending update came from a snapshot replacement or a valid patch,
	// apply it cleanly now that local drafts have been discarded.
	if pending.Patch.Revision == pending.Patch.BaseRevision+1 {
		return c.ApplyPatch(pending.Patch)
	}
	title := ""
	if pending.Patch.Title != nil {
		title = *pending.Patch.Title
	}
	return c.ApplyEnvelope(viewsv1.ViewEnvelope{
		APIVersion: pending.Patch.APIVersion,
		ViewID:     pending.Patch.ViewID,
		Kind:       pending.Patch.Kind,
		Title:      title,
		Revision:   pending.Patch.Revision,
		Payload:    pending.Patch.Payload,
	})
}

// IsTreeNodeExpanded reports Go-owned expansion state for a Tree node.
func (c *ViewController) IsTreeNodeExpanded(nodeID string, defaultExpanded bool) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if v, ok := c.treeExpanded[nodeID]; ok {
		return v
	}
	return defaultExpanded
}

// ToggleTreeNode flips Go-owned expansion state for nodeID.
func (c *ViewController) ToggleTreeNode(nodeID string, defaultExpanded bool) bool {
	c.mu.Lock()
	cur := defaultExpanded
	if v, ok := c.treeExpanded[nodeID]; ok {
		cur = v
	}
	nextState := !cur
	c.treeExpanded[nodeID] = nextState
	next := c.bumpTickLocked()
	c.mu.Unlock()
	c.publishTick(next)
	return nextState
}

// Envelope returns a copy of the current (last known valid) ViewEnvelope.
func (c *ViewController) Envelope() viewsv1.ViewEnvelope {
	c.mu.RLock()
	defer c.mu.RUnlock()
	env := c.envelope
	if len(env.Payload) > 0 {
		env.Payload = append(json.RawMessage(nil), env.Payload...)
	}
	return env
}

// Spec returns the decoded view specification for the current snapshot.
func (c *ViewController) Spec() any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.spec
}

// Revision returns the current snapshot revision (0 before first envelope).
func (c *ViewController) Revision() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.envelope.Revision
}

// Status returns the current host rendering status.
func (c *ViewController) Status() viewsv1.ViewStatus {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

// Frozen reports whether the view is frozen on its last known valid snapshot
// after a timeout or crash.
func (c *ViewController) Frozen() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.isFrozenLocked()
}

func (c *ViewController) isFrozenLocked() bool {
	return c.status == viewsv1.StatusTimedOut || c.status == viewsv1.StatusCrashed
}

// FallbackControls returns the active fallback banner controls.
func (c *ViewController) FallbackControls() viewsv1.FallbackControls {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.fallback
}

// PendingRemoteUpdate returns a copy of any staged remote update blocked by
// Go-local draft protection, or nil when there is no conflict.
func (c *ViewController) PendingRemoteUpdate() *PendingRemoteUpdate {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.pending == nil {
		return nil
	}
	cp := *c.pending
	cp.DirtyFields = append([]string(nil), c.pending.DirtyFields...)
	cp.Patch.Payload = append(json.RawMessage(nil), c.pending.Patch.Payload...)
	return &cp
}

// DraftState computes the current Go-owned DraftState for Form or Editor views.
func (c *ViewController) DraftState() viewsv1.DraftState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.draftStateLocked()
}

// StreamBuffer returns the attached MarkdownStreamBuffer if one is active.
func (c *ViewController) StreamBuffer() *MarkdownStreamBuffer {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.stream
}

// RetryCount returns how many times TriggerRetry has been invoked.
func (c *ViewController) RetryCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.retryCount
}

// ForceStopCount returns how many times TriggerForceStop has been invoked.
func (c *ViewController) ForceStopCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.forceStopCount
}

func (c *ViewController) draftStateLocked() viewsv1.DraftState {
	if !c.hasSnapshot {
		return viewsv1.DraftState{}
	}
	switch c.envelope.Kind {
	case viewsv1.KindForm:
		if c.formLocal == nil {
			return viewsv1.DraftState{}
		}
		dirty := make(map[string]bool)
		for id, isDirty := range c.formLocal.dirtyFields {
			if isDirty {
				dirty[id] = true
			}
		}
		for id, sig := range c.formLocal.textSignals {
			if sig.Peek() != c.formLocal.baseValues[id] {
				dirty[id] = true
			}
		}
		for id, sig := range c.formLocal.boolSignals {
			if strconv.FormatBool(sig.Peek()) != c.formLocal.baseValues[id] {
				dirty[id] = true
			}
		}
		return viewsv1.DraftState{
			HasActiveDraft: len(dirty) > 0,
			DirtyFields:    dirty,
		}
	case viewsv1.KindEditor:
		if c.editorLocal == nil || c.editorLocal.state == nil || c.editorLocal.state.Buffer == nil {
			return viewsv1.DraftState{}
		}
		dirty := c.editorLocal.dirty || c.editorLocal.state.Buffer.String() != c.editorLocal.baseContent
		return viewsv1.DraftState{
			HasActiveDraft: dirty,
		}
	default:
		return viewsv1.DraftState{}
	}
}

func (c *ViewController) syncKindStateLocked(kind viewsv1.ViewKind, spec any, reset bool) ([]func(), error) {
	if reset {
		c.formLocal = nil
		c.editorLocal = nil
		c.diffState = nil
		c.diffSource = ""
		c.stream = nil
		clear(c.treeExpanded)
	}

	var updates []func()
	switch kind {
	case viewsv1.KindForm:
		fs, _ := spec.(viewsv1.FormSpec)
		updates = c.syncFormStateLocked(fs)
	case viewsv1.KindEditor:
		es, _ := spec.(viewsv1.EditorSpec)
		c.syncEditorStateLocked(es)
	case viewsv1.KindDiff:
		ds, _ := spec.(viewsv1.DiffSpec)
		c.syncDiffStateLocked(ds)
	case viewsv1.KindMarkdown:
		ms, _ := spec.(viewsv1.MarkdownSpec)
		if err := c.syncMarkdownStateLocked(ms, reset); err != nil {
			return nil, err
		}
	}
	return updates, nil
}

func (c *ViewController) syncFormStateLocked(spec viewsv1.FormSpec) []func() {
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	var updates []func()
	for _, f := range spec.Fields {
		if f.Kind == viewsv1.FieldBoolean {
			sig, exists := c.formLocal.boolSignals[f.ID]
			if !exists {
				initVal := false
				if f.DefaultValue != nil {
					initVal = parseBoolString(*f.DefaultValue)
				}
				c.formLocal.boolSignals[f.ID] = ui.NewSignal(initVal)
				c.formLocal.baseValues[f.ID] = strconv.FormatBool(initVal)
			} else if f.DefaultValue != nil && !c.formLocal.dirtyFields[f.ID] {
				nextVal := parseBoolString(*f.DefaultValue)
				c.formLocal.baseValues[f.ID] = strconv.FormatBool(nextVal)
				sRef := sig
				updates = append(updates, func() { sRef.Set(nextVal) })
			}
			continue
		}

		sig, exists := c.formLocal.textSignals[f.ID]
		if !exists {
			initVal := ""
			if f.DefaultValue != nil {
				initVal = *f.DefaultValue
			} else if f.Kind == viewsv1.FieldSelect && len(f.Options) > 0 {
				initVal = f.Options[0]
			}
			c.formLocal.textSignals[f.ID] = ui.NewSignal(initVal)
			c.formLocal.baseValues[f.ID] = initVal
		} else if f.DefaultValue != nil && !c.formLocal.dirtyFields[f.ID] {
			nextVal := *f.DefaultValue
			c.formLocal.baseValues[f.ID] = nextVal
			sRef := sig
			updates = append(updates, func() { sRef.Set(nextVal) })
		}
	}
	return updates
}

func (c *ViewController) newEditorLocalLocked(path, language string, readOnly bool) *editorLocalState {
	buf := editor.NewBuffer("")
	if lang := resolveEditorLanguage(path, language); lang != nil {
		buf.SetLanguage(lang)
	}
	st := &editor.State{
		Buffer:   buf,
		ReadOnly: readOnly,
		SoftWrap: false,
		Label:    "Declarative Editor " + path,
	}
	applyEditorTheme(st, c.tokens)
	return &editorLocalState{
		state:    st,
		path:     path,
		language: language,
	}
}

func (c *ViewController) syncEditorStateLocked(spec viewsv1.EditorSpec) {
	if c.editorLocal == nil {
		c.editorLocal = c.newEditorLocalLocked(spec.Path, spec.Language, spec.ReadOnly || c.envelope.ReadOnly)
	}
	el := c.editorLocal
	el.path = spec.Path
	el.language = spec.Language
	el.state.ReadOnly = spec.ReadOnly || c.envelope.ReadOnly || c.isFrozenLocked()
	if lang := resolveEditorLanguage(spec.Path, spec.Language); lang != nil {
		el.state.Buffer.SetLanguage(lang)
	}
	if spec.InitialContent != nil && !el.dirty {
		el.state.Buffer.Reset(*spec.InitialContent)
		el.baseContent = *spec.InitialContent
	}
	diags := convertEditorDiagnostics(el.state.Buffer, spec.Diagnostics)
	el.state.SetDiagnostics(el.state.Buffer.Version(), diags)
}

func (c *ViewController) syncDiffStateLocked(spec viewsv1.DiffSpec) {
	if c.diffState != nil && c.diffSource == spec.UnifiedDiff {
		applyDiffTheme(c.diffState, c.tokens)
		return
	}
	c.diffSource = spec.UnifiedDiff
	c.diffState = buildDeclarativeDiffState(spec, c.tokens)
}

func (c *ViewController) syncMarkdownStateLocked(spec viewsv1.MarkdownSpec, reset bool) error {
	if spec.StreamID == "" {
		if reset {
			c.stream = nil
		}
		return nil
	}
	if c.stream != nil && c.stream.streamID == spec.StreamID {
		return nil
	}
	buf, err := NewMarkdownStreamBuffer(
		spec.StreamID,
		viewsv1.StreamKindMarkdown,
		viewsv1.DefaultStreamMaxBytes,
		spec.MaxParagraphBytes,
	)
	if err != nil {
		return err
	}
	c.stream = buf
	return nil
}

func (c *ViewController) formTextSignal(fieldID string) *ui.Signal[string] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	sig, ok := c.formLocal.textSignals[fieldID]
	if !ok {
		sig = ui.NewSignal("")
		c.formLocal.textSignals[fieldID] = sig
	}
	return sig
}

func (c *ViewController) formBoolSignal(fieldID string) *ui.Signal[bool] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.formLocal == nil {
		c.formLocal = newFormLocalState()
	}
	sig, ok := c.formLocal.boolSignals[fieldID]
	if !ok {
		sig = ui.NewSignal(false)
		c.formLocal.boolSignals[fieldID] = sig
	}
	return sig
}

func (c *ViewController) diffStateRef() *editor.DiffState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.diffState
}

func (c *ViewController) markdownLinkHandler() func(string) {
	c.mu.RLock()
	viewID := c.envelope.ViewID
	cb := c.callbacks.OnMarkdownLink
	c.mu.RUnlock()
	if cb == nil {
		return nil
	}
	return func(url string) {
		cb(viewID, url)
	}
}

func conflictingFields(kind viewsv1.ViewKind, spec any, draft viewsv1.DraftState) []string {
	if kind != viewsv1.KindForm {
		return nil
	}
	fs, ok := spec.(viewsv1.FormSpec)
	if !ok {
		return nil
	}
	var out []string
	for _, f := range fs.Fields {
		if f.DefaultValue == nil {
			continue
		}
		if draft.HasDirtyField(f.ID) || (len(draft.DirtyFields) == 0 && draft.HasActiveDraft) {
			out = append(out, f.ID)
		}
	}
	sort.Strings(out)
	return out
}

func parseBoolString(v string) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "true", "1", "yes", "on":
		return true
	default:
		return false
	}
}
