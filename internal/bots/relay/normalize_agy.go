package relay

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// MaxHostNormalizeBytes bounds concurrent host-wide Antigravity tools/list buffering at 16 MiB.
	MaxHostNormalizeBytes = 16 * 1024 * 1024
	// MaxNormalizedBodyBytes caps a single normalized JSON body or SSE event at 2 MiB.
	MaxNormalizedBodyBytes = 2 * 1024 * 1024
	// OutputExpansionFactor reserves 3x input size to accommodate schema expansion.
	OutputExpansionFactor = 3
	// InitialChunkedReserveBytes is the initial reservation for chunked/SSE normalization.
	InitialChunkedReserveBytes = 256 * 1024
	// DefaultNormalizeIODeadline bounds each wait/read/write step while holding host normalize budget.
	DefaultNormalizeIODeadline = 15 * time.Second
	// MaxToolsListRequestBytes caps request-body inspection when extracting tools/list IDs.
	MaxToolsListRequestBytes = 16 * 1024
	// MaxSchemaDepth bounds recursive JSON schema normalization depth.
	MaxSchemaDepth = 64
	// MaxPatternLength drops overly long regex patterns before RE2 validation.
	MaxPatternLength = 1 << 16
)

var (
	mapOfSchemasKeys = map[string]bool{
		"properties":        true,
		"patternProperties": true,
		"$defs":             true,
		"definitions":       true,
		"dependentSchemas":  true,
	}
	singleSchemaKeys = map[string]bool{
		"additionalItems":       true,
		"additionalProperties":  true,
		"unevaluatedItems":      true,
		"unevaluatedProperties": true,
		"contains":              true,
		"propertyNames":         true,
		"not":                   true,
		"if":                    true,
		"then":                  true,
		"else":                  true,
	}
	arrayOfSchemasKeys = map[string]bool{
		"anyOf":       true,
		"oneOf":       true,
		"allOf":       true,
		"prefixItems": true,
	}
	primitiveItemTypes = map[string]bool{
		"string":  true,
		"number":  true,
		"integer": true,
		"boolean": true,
	}
	constraintSchemaKeys = map[string]bool{
		"type": true, "$ref": true, "$dynamicRef": true, "$recursiveRef": true,
		"anyOf": true, "oneOf": true, "allOf": true, "enum": true, "const": true,
		"properties": true, "patternProperties": true, "additionalProperties": true,
		"unevaluatedProperties": true, "propertyNames": true, "required": true,
		"minProperties": true, "maxProperties": true, "dependentRequired": true,
		"dependentSchemas": true, "dependencies": true, "items": true, "prefixItems": true,
		"additionalItems": true, "unevaluatedItems": true, "contains": true, "minItems": true,
		"maxItems": true, "uniqueItems": true, "minContains": true, "maxContains": true,
		"minimum": true, "maximum": true, "exclusiveMinimum": true, "exclusiveMaximum": true,
		"multipleOf": true, "minLength": true, "maxLength": true, "pattern": true,
		"format": true, "not": true, "if": true, "then": true, "else": true,
	}
	reTopLevelJSONID = regexp.MustCompile(`"id"\s*:\s*(?:"((?:\\.|[^"\\])*)"|(-?\d+))`)
)

type budgetWaiter struct {
	bytes int
	ready chan struct{}
}

// HostNormalizeBudget enforces a host-wide 16 MiB buffering budget across
// concurrent Antigravity MCP tools/list JSON and SSE normalizations.
type HostNormalizeBudget struct {
	mu         sync.Mutex
	maxBytes   int
	reserved   int
	ioDeadline time.Duration
	waiters    []*budgetWaiter
}

// NewHostNormalizeBudget creates a HostNormalizeBudget capped at maxBytes (default 16 MiB).
func NewHostNormalizeBudget(maxBytes int) *HostNormalizeBudget {
	if maxBytes <= 0 {
		maxBytes = MaxHostNormalizeBytes
	}
	return &HostNormalizeBudget{
		maxBytes:   maxBytes,
		ioDeadline: DefaultNormalizeIODeadline,
	}
}

// SetIODeadline overrides the per-step wait/read/write deadline while holding budget.
func (b *HostNormalizeBudget) SetIODeadline(d time.Duration) {
	if d <= 0 {
		return
	}
	b.mu.Lock()
	b.ioDeadline = d
	b.mu.Unlock()
}

func (b *HostNormalizeBudget) stepDeadline() time.Duration {
	b.mu.Lock()
	d := b.ioDeadline
	b.mu.Unlock()
	if d <= 0 {
		return DefaultNormalizeIODeadline
	}
	return d
}

// Reserved returns the total bytes currently reserved across all active streams.
func (b *HostNormalizeBudget) Reserved() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reserved
}

// NewReservation creates a single-stream byte budget handle bound to b.
func (b *HostNormalizeBudget) NewReservation() *BudgetReservation {
	return &BudgetReservation{host: b}
}

func (b *HostNormalizeBudget) wakeWaitersLocked() {
	for len(b.waiters) > 0 && b.reserved+b.waiters[0].bytes <= b.maxBytes {
		head := b.waiters[0]
		b.waiters = b.waiters[1:]
		b.reserved += head.bytes
		close(head.ready)
	}
}

// BudgetReservation tracks one stream's reserved share of a HostNormalizeBudget.
type BudgetReservation struct {
	host *HostNormalizeBudget
	held int
}

// Held returns the bytes currently reserved by this handle.
func (r *BudgetReservation) Held() int {
	return r.held
}

// ReserveInitial waits in FIFO order until bytes can be reserved or ctx cancels.
func (r *BudgetReservation) ReserveInitial(ctx context.Context, bytes int) (bool, error) {
	if bytes <= 0 || r.held > 0 {
		return true, nil
	}
	if bytes > r.host.maxBytes {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r.host.mu.Lock()
	if len(r.host.waiters) == 0 && r.host.reserved+bytes <= r.host.maxBytes {
		r.host.reserved += bytes
		r.held += bytes
		r.host.mu.Unlock()
		return true, nil
	}
	waiter := &budgetWaiter{bytes: bytes, ready: make(chan struct{})}
	r.host.waiters = append(r.host.waiters, waiter)
	r.host.mu.Unlock()

	select {
	case <-waiter.ready:
		r.held += bytes
		return true, nil
	case <-ctx.Done():
		r.host.mu.Lock()
		removed := false
		for i, w := range r.host.waiters {
			if w == waiter {
				r.host.waiters = append(r.host.waiters[:i], r.host.waiters[i+1:]...)
				removed = true
				break
			}
		}
		if removed {
			r.host.wakeWaitersLocked()
		} else {
			select {
			case <-waiter.ready:
				r.host.reserved -= bytes
				if r.host.reserved < 0 {
					r.host.reserved = 0
				}
				r.host.wakeWaitersLocked()
			default:
			}
		}
		r.host.mu.Unlock()
		return false, ctx.Err()
	}
}

// TryGrowForInput attempts to grow the reservation to cover inputTotal * OutputExpansionFactor.
func (r *BudgetReservation) TryGrowForInput(inputTotal int) bool {
	if inputTotal > MaxNormalizedBodyBytes {
		return false
	}
	need := inputTotal * OutputExpansionFactor
	if need <= r.held {
		return true
	}
	return r.adjust(need)
}

// SettleToOutput shrinks or grows the reservation to match outputBytes.
func (r *BudgetReservation) SettleToOutput(outputBytes int) bool {
	return r.adjust(outputBytes)
}

// Release frees all bytes reserved by this handle and wakes FIFO waiters.
func (r *BudgetReservation) Release() {
	r.adjust(0)
}

func (r *BudgetReservation) adjust(target int) bool {
	delta := target - r.held
	if delta == 0 {
		return true
	}
	r.host.mu.Lock()
	defer r.host.mu.Unlock()
	if delta > 0 {
		if r.host.reserved+delta > r.host.maxBytes {
			return false
		}
		r.host.reserved += delta
		r.held = target
		return true
	}
	r.host.reserved += delta
	if r.host.reserved < 0 {
		r.host.reserved = 0
	}
	r.held = target
	r.host.wakeWaitersLocked()
	return true
}

// ExtractToolsListRequestIDs returns the canonical JSON-RPC request IDs whose
// method is "tools/list" from a single or batch JSON-RPC request body.
func ExtractToolsListRequestIDs(body []byte) map[string]bool {
	if len(body) == 0 || len(body) > MaxToolsListRequestBytes {
		return nil
	}
	if !bytes.Contains(body, []byte("tools/list")) && !bytes.Contains(body, []byte(`tools\/list`)) {
		return nil
	}
	var payload any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&payload); err != nil {
		return nil
	}
	var entries []any
	if arr, ok := payload.([]any); ok {
		entries = arr
	} else {
		entries = []any{payload}
	}
	ids := make(map[string]bool)
	for _, entry := range entries {
		m, ok := entry.(map[string]any)
		if !ok || m["method"] != "tools/list" {
			continue
		}
		if key, ok := canonicalRPCID(m["id"]); ok {
			ids[key] = true
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return ids
}

func canonicalRPCID(v any) (string, bool) {
	switch id := v.(type) {
	case string:
		return "s:" + id, true
	case json.Number:
		return "n:" + id.String(), true
	case float64:
		return "n:" + strconv.FormatFloat(id, 'f', -1, 64), true
	case int:
		return "n:" + strconv.Itoa(id), true
	case int64:
		return "n:" + strconv.FormatInt(id, 10), true
	default:
		return "", false
	}
}

// NormalizeToolsListMessage normalizes every matching JSON-RPC tools/list
// response (single object or batch) for Antigravity schema compatibility.
func NormalizeToolsListMessage(msg any, matchingIDs map[string]bool) (any, bool) {
	apply := func(entry any) (any, bool) {
		m, ok := entry.(map[string]any)
		if !ok {
			return entry, false
		}
		if _, hasMethod := m["method"]; hasMethod {
			return entry, false
		}
		res, hasResult := m["result"]
		if !hasResult {
			return entry, false
		}
		if matchingIDs != nil {
			key, ok := canonicalRPCID(m["id"])
			if !ok || !matchingIDs[key] {
				return entry, false
			}
		}
		nextRes, changed := normalizeToolsListResult(res)
		if !changed {
			return entry, false
		}
		cp := make(map[string]any, len(m))
		for k, v := range m {
			cp[k] = v
		}
		cp["result"] = nextRes
		return cp, true
	}
	if arr, ok := msg.([]any); ok {
		var out []any
		for i, item := range arr {
			upd, changed := apply(item)
			if changed {
				if out == nil {
					out = make([]any, len(arr))
					copy(out, arr)
				}
				out[i] = upd
			}
		}
		if out != nil {
			return out, true
		}
		return msg, false
	}
	return apply(msg)
}

func normalizeToolsListResult(res any) (any, bool) {
	obj, ok := res.(map[string]any)
	if !ok {
		return res, false
	}
	tools, ok := obj["tools"].([]any)
	if !ok {
		return res, false
	}
	var nextTools []any
	for i, rawTool := range tools {
		tool, ok := rawTool.(map[string]any)
		if !ok {
			continue
		}
		schema, hasSchema := tool["inputSchema"]
		if !hasSchema {
			continue
		}
		nextSchema, changed := NormalizeAntigravitySchema(schema)
		if changed {
			if nextTools == nil {
				nextTools = make([]any, len(tools))
				copy(nextTools, tools)
			}
			tCopy := make(map[string]any, len(tool))
			for k, v := range tool {
				tCopy[k] = v
			}
			tCopy["inputSchema"] = nextSchema
			nextTools[i] = tCopy
		}
	}
	if nextTools == nil {
		return res, false
	}
	out := make(map[string]any, len(obj))
	for k, v := range obj {
		out[k] = v
	}
	out["tools"] = nextTools
	return out, true
}

// NormalizeAntigravitySchema fills missing array items and strips non-RE2
// pattern/patternProperties entries so Antigravity (agy) never rejects the toolbox.
func NormalizeAntigravitySchema(schema any) (any, bool) {
	return normalizeSchemaNode(schema, 0)
}

func normalizeSchemaNode(value any, depth int) (any, bool) {
	obj, ok := value.(map[string]any)
	if !ok || depth >= MaxSchemaDepth {
		return value, false
	}
	out := obj
	changed := false
	ensureCopy := func() map[string]any {
		if !changed {
			cp := make(map[string]any, len(obj)+1)
			for k, v := range obj {
				cp[k] = v
			}
			out = cp
			changed = true
		}
		return out
	}

	arrayType := false
	hasItems := false
	var currentItems any

	for k, field := range obj {
		switch {
		case k == "type":
			arrayType = isArraySchemaType(field)
		case k == "items":
			hasItems = true
			currentItems = field
		case mapOfSchemasKeys[k] || k == "dependencies":
			if subMap, ok := field.(map[string]any); ok {
				if next, ch := normalizeSchemaMap(subMap, k, depth+1); ch {
					ensureCopy()[k] = next
				}
			}
		case k == "pattern":
			if pat, ok := field.(string); ok && !isRE2Compatible(pat) {
				delete(ensureCopy(), "pattern")
			}
		case singleSchemaKeys[k]:
			if _, ok := field.(map[string]any); ok {
				if next, ch := normalizeSchemaNode(field, depth+1); ch {
					ensureCopy()[k] = next
				}
			}
		case arrayOfSchemasKeys[k]:
			if subList, ok := field.([]any); ok {
				if next, ch := normalizeSchemaList(subList, depth+1); ch {
					ensureCopy()[k] = next
				}
			}
		}
	}

	normPrefix := out["prefixItems"]
	if !arrayType {
		if hasItems {
			switch it := currentItems.(type) {
			case map[string]any:
				if next, ch := normalizeSchemaNode(it, depth+1); ch {
					ensureCopy()["items"] = next
				}
			case []any:
				if next, ch := normalizeSchemaList(it, depth+1); ch {
					ensureCopy()["items"] = next
				}
			}
		}
		return out, changed
	}

	switch it := currentItems.(type) {
	case map[string]any:
		next, ch := normalizeSchemaNode(it, depth+1)
		nextObj, isObj := next.(map[string]any)
		if isObj && !hasSchemaConstraintKey(nextObj) {
			filled := make(map[string]any, len(nextObj)+1)
			for k, v := range nextObj {
				filled[k] = v
			}
			filled["type"] = "string"
			ensureCopy()["items"] = filled
		} else if ch {
			ensureCopy()["items"] = next
		}
	case []any:
		tuple, _ := normalizeSchemaList(it, depth+1)
		derived, _ := fallbackItemsFromTuple(tuple)
		ensureCopy()["items"] = derived
		if addItems, exists := obj["additionalItems"]; exists && addItems == false {
			ensureCopy()["maxItems"] = clampMaxItems(out["maxItems"], len(it))
		}
	default:
		derived, movedSingle := fallbackItemsFromTuple(normPrefix)
		ensureCopy()["items"] = derived
		if movedSingle {
			delete(ensureCopy(), "prefixItems")
		}
		if currentItems == false {
			limit := 0
			if pArr, ok := normPrefix.([]any); ok {
				limit = len(pArr)
			}
			ensureCopy()["maxItems"] = clampMaxItems(out["maxItems"], limit)
		}
	}
	return out, changed
}

func normalizeSchemaMap(m map[string]any, keyword string, depth int) (map[string]any, bool) {
	var out map[string]any
	ensureCopy := func() map[string]any {
		if out == nil {
			out = make(map[string]any, len(m))
			for k, v := range m {
				out[k] = v
			}
		}
		return out
	}
	for k, v := range m {
		if keyword == "patternProperties" && !isRE2Compatible(k) {
			delete(ensureCopy(), k)
			continue
		}
		if keyword == "dependencies" {
			if _, ok := v.(map[string]any); !ok {
				continue
			}
		}
		if next, ch := normalizeSchemaNode(v, depth); ch {
			ensureCopy()[k] = next
		}
	}
	if out != nil {
		return out, true
	}
	return m, false
}

func normalizeSchemaList(list []any, depth int) ([]any, bool) {
	var out []any
	for i, item := range list {
		if next, ch := normalizeSchemaNode(item, depth); ch {
			if out == nil {
				out = make([]any, len(list))
				copy(out, list)
			}
			out[i] = next
		}
	}
	if out != nil {
		return out, true
	}
	return list, false
}

func isArraySchemaType(t any) bool {
	switch v := t.(type) {
	case string:
		return strings.EqualFold(v, "array")
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok && strings.EqualFold(s, "array") {
				return true
			}
		}
	}
	return false
}

func hasSchemaConstraintKey(obj map[string]any) bool {
	for k, v := range obj {
		if constraintSchemaKeys[k] && v != nil {
			return true
		}
	}
	return false
}

func fallbackItemsFromTuple(tuple any) (map[string]any, bool) {
	arr, ok := tuple.([]any)
	if !ok || len(arr) == 0 {
		return map[string]any{"type": "string"}, false
	}
	objs := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return map[string]any{"type": "string"}, false
		}
		objs = append(objs, m)
	}
	if len(objs) == 1 {
		only := objs[0]
		if hasSchemaConstraintKey(only) {
			return only, true
		}
		cp := make(map[string]any, len(only)+1)
		for k, v := range only {
			cp[k] = v
		}
		cp["type"] = "string"
		return cp, true
	}
	firstType, _ := objs[0]["type"].(string)
	firstLower := strings.ToLower(firstType)
	if primitiveItemTypes[firstLower] {
		allMatch := true
		for _, o := range objs[1:] {
			t, _ := o["type"].(string)
			if strings.ToLower(t) != firstLower {
				allMatch = false
				break
			}
		}
		if allMatch {
			return map[string]any{"type": firstLower}, false
		}
	}
	return map[string]any{"type": "string"}, false
}

func clampMaxItems(existing any, limit int) int {
	switch v := existing.(type) {
	case int:
		if v >= 0 && v < limit {
			return v
		}
	case float64:
		iv := int(v)
		if float64(iv) == v && iv >= 0 && iv < limit {
			return iv
		}
	case json.Number:
		if iv, err := v.Int64(); err == nil && iv >= 0 && int(iv) < limit {
			return int(iv)
		}
	}
	return limit
}

func isRE2Compatible(pat string) bool {
	if len(pat) > MaxPatternLength {
		return false
	}
	_, err := regexp.Compile(pat)
	return err == nil
}

func mayNeedSchemaNormalization(raw []byte) bool {
	if bytes.Contains(raw, []byte("array")) ||
		bytes.Contains(raw, []byte("ARRAY")) ||
		bytes.Contains(raw, []byte("pattern")) ||
		bytes.Contains(raw, []byte(`\u`)) {
		return true
	}
	for i := 0; i <= len(raw)-5; i++ {
		if (raw[i]|0x20) == 'a' &&
			(raw[i+1]|0x20) == 'r' &&
			(raw[i+2]|0x20) == 'r' &&
			(raw[i+3]|0x20) == 'a' &&
			(raw[i+4]|0x20) == 'y' {
			return true
		}
	}
	return false
}

// StreamNormalizedResponse streams upstream to w, rewriting Antigravity
// tools/list JSON and SSE responses within budget when normalizeForAgy is true.
// It returns whether HTTP response headers were already written to w.
func StreamNormalizedResponse(
	ctx context.Context,
	budget *HostNormalizeBudget,
	w http.ResponseWriter,
	reqMethod string,
	reqBody []byte,
	upstream *http.Response,
	normalizeForAgy bool,
) (bool, error) {
	ct := strings.ToLower(upstream.Header.Get("Content-Type"))
	isJSON := strings.Contains(ct, "application/json")
	isSSE := strings.Contains(ct, "text/event-stream")
	if !normalizeForAgy ||
		reqMethod != http.MethodPost ||
		upstream.StatusCode < 200 || upstream.StatusCode >= 300 ||
		upstream.StatusCode == http.StatusNoContent ||
		upstream.Body == nil ||
		(!isJSON && !isSSE) {
		return true, streamUpstreamDirect(w, upstream)
	}
	ids := ExtractToolsListRequestIDs(reqBody)
	if len(ids) == 0 {
		return true, streamUpstreamDirect(w, upstream)
	}
	if budget == nil {
		budget = NewHostNormalizeBudget(MaxHostNormalizeBytes)
	}
	if isJSON {
		return streamNormalizedJSON(ctx, budget, w, upstream, ids)
	}
	return streamNormalizedSSE(ctx, budget, w, upstream, ids)
}

func reserveInitialWithDeadline(ctx context.Context, resv *BudgetReservation, bytes int, deadline time.Duration) (bool, error) {
	stepCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	return resv.ReserveInitial(stepCtx, bytes)
}

func readBodyChunkWithDeadline(body io.ReadCloser, buf []byte, bounded bool, deadline time.Duration) (int, error) {
	if !bounded {
		return body.Read(buf)
	}
	var timedOut atomic.Bool
	timer := time.AfterFunc(deadline, func() {
		timedOut.Store(true)
		_ = body.Close()
	})
	n, err := body.Read(buf)
	timer.Stop()
	if timedOut.Load() && err != nil {
		return 0, context.DeadlineExceeded
	}
	return n, err
}

func writeChunkWithDeadline(w http.ResponseWriter, flusher http.Flusher, p []byte, bounded bool, deadline time.Duration) error {
	if len(p) == 0 {
		return nil
	}
	if bounded {
		rc := http.NewResponseController(w)
		if rc.SetWriteDeadline(time.Now().Add(deadline)) == nil {
			defer func() { _ = rc.SetWriteDeadline(time.Time{}) }()
		}
	}
	if _, err := w.Write(p); err != nil {
		return err
	}
	if flusher != nil {
		flusher.Flush()
	}
	return nil
}

func streamNormalizedJSON(
	ctx context.Context,
	budget *HostNormalizeBudget,
	w http.ResponseWriter,
	upstream *http.Response,
	ids map[string]bool,
) (bool, error) {
	resv := budget.NewReservation()
	defer resv.Release()
	deadline := budget.stepDeadline()

	passthrough := false
	declared := upstream.ContentLength
	if declared > MaxNormalizedBodyBytes {
		passthrough = true
	} else {
		initial := InitialChunkedReserveBytes
		if declared > 0 {
			initial = int(declared) * OutputExpansionFactor
		}
		ok, err := reserveInitialWithDeadline(ctx, resv, initial, deadline)
		if err != nil {
			return false, err
		}
		if !ok {
			passthrough = true
		}
	}

	writeUpstreamHeaders(w, upstream)
	flusher, _ := w.(http.Flusher)

	var buf bytes.Buffer
	tmp := make([]byte, 32*1024)
	for {
		n, readErr := readBodyChunkWithDeadline(upstream.Body, tmp, !passthrough && resv.Held() > 0, deadline)
		if n > 0 {
			chunk := tmp[:n]
			if passthrough {
				if err := writeChunkWithDeadline(w, flusher, chunk, false, deadline); err != nil {
					return true, err
				}
			} else if !resv.TryGrowForInput(buf.Len() + len(chunk)) {
				passthrough = true
				if buf.Len() > 0 {
					if err := writeChunkWithDeadline(w, flusher, buf.Bytes(), true, deadline); err != nil {
						return true, err
					}
					buf.Reset()
				}
				resv.Release()
				if err := writeChunkWithDeadline(w, flusher, chunk, false, deadline); err != nil {
					return true, err
				}
			} else {
				buf.Write(chunk)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return true, readErr
		}
	}

	if !passthrough && buf.Len() > 0 {
		raw := buf.Bytes()
		payload := raw
		if mayNeedSchemaNormalization(raw) {
			var parsed any
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.UseNumber()
			if err := dec.Decode(&parsed); err == nil {
				if norm, changed := NormalizeToolsListMessage(parsed, ids); changed {
					if encoded, mErr := json.Marshal(norm); mErr == nil {
						payload = encoded
					}
				}
			}
		}
		out := raw
		if resv.SettleToOutput(len(payload)) {
			out = payload
		}
		if err := writeChunkWithDeadline(w, flusher, out, true, deadline); err != nil {
			return true, err
		}
	}
	return true, nil
}

type sseScanState struct {
	afterCR           bool
	lineEnded         bool
	pendingTrailingLF bool
}

func findNextSSEEventEnd(chunk []byte, start int, st *sseScanState) int {
	for i := start; i < len(chunk); i++ {
		b := chunk[i]
		if b == '\n' {
			if st.afterCR {
				st.afterCR = false
			} else if st.lineEnded {
				st.lineEnded = false
				return i + 1
			} else {
				st.lineEnded = true
			}
		} else if b == '\r' {
			if st.lineEnded {
				st.afterCR = false
				st.lineEnded = false
				if i+1 < len(chunk) {
					if chunk[i+1] == '\n' {
						return i + 2
					}
					return i + 1
				}
				st.pendingTrailingLF = true
				return i + 1
			}
			st.afterCR = true
			st.lineEnded = true
		} else {
			st.afterCR = false
			st.lineEnded = false
		}
	}
	return -1
}

func streamNormalizedSSE(
	ctx context.Context,
	budget *HostNormalizeBudget,
	w http.ResponseWriter,
	upstream *http.Response,
	ids map[string]bool,
) (bool, error) {
	resv := budget.NewReservation()
	defer resv.Release()
	deadline := budget.stepDeadline()

	remaining := make(map[string]bool, len(ids))
	for k := range ids {
		remaining[k] = true
	}

	if _, err := reserveInitialWithDeadline(ctx, resv, InitialChunkedReserveBytes, deadline); err != nil {
		return false, err
	}
	writeUpstreamHeaders(w, upstream)
	flusher, _ := w.(http.Flusher)

	var eventBuf bytes.Buffer
	var oversizedHead, oversizedTail []byte
	skippingOversized := false
	isFirstEvent := true
	var scan sseScanState

	writeAndFlush := func(p []byte, bounded bool) error {
		return writeChunkWithDeadline(w, flusher, p, bounded, deadline)
	}

	flushEvent := func(raw []byte) error {
		norm := normalizeSSEEvent(raw, remaining, isFirstEvent)
		isFirstEvent = false
		out := raw
		if resv.SettleToOutput(len(norm)) {
			out = norm
		}
		err := writeAndFlush(out, true)
		resv.Release()
		return err
	}

	flushOversizedStart := func(tail []byte) error {
		prev := eventBuf.Bytes()
		if len(prev) > 0 {
			oversizedHead = append([]byte(nil), prev[:min(512, len(prev))]...)
		} else {
			oversizedHead = append([]byte(nil), tail[:min(512, len(tail))]...)
		}
		oversizedTail = appendSampleTail(nil, tail)
		if len(prev) > 0 {
			if err := writeAndFlush(prev, true); err != nil {
				return err
			}
			eventBuf.Reset()
		}
		resv.Release()
		return writeAndFlush(tail, false)
	}

	tmp := make([]byte, 32*1024)
	for {
		if len(remaining) > 0 && !skippingOversized && resv.Held() == 0 {
			if _, err := reserveInitialWithDeadline(ctx, resv, InitialChunkedReserveBytes, deadline); err != nil {
				return true, err
			}
		}
		n, readErr := readBodyChunkWithDeadline(upstream.Body, tmp, resv.Held() > 0, deadline)
		if n > 0 {
			chunk := tmp[:n]
			cursor := 0
			if scan.pendingTrailingLF {
				scan.pendingTrailingLF = false
				if chunk[0] == '\n' {
					if err := writeAndFlush(chunk[:1], resv.Held() > 0); err != nil {
						return true, err
					}
					cursor = 1
				}
			}
			for cursor < len(chunk) {
				if len(remaining) == 0 && eventBuf.Len() == 0 && !skippingOversized {
					resv.Release()
					if err := writeAndFlush(chunk[cursor:], false); err != nil {
						return true, err
					}
					break
				}
				if !skippingOversized && resv.Held() == 0 {
					if _, err := reserveInitialWithDeadline(ctx, resv, InitialChunkedReserveBytes, deadline); err != nil {
						return true, err
					}
				}
				end := findNextSSEEventEnd(chunk, cursor, &scan)
				if end == -1 {
					tail := chunk[cursor:]
					if skippingOversized {
						oversizedTail = appendSampleTail(oversizedTail, tail)
						if err := writeAndFlush(tail, false); err != nil {
							return true, err
						}
					} else if resv.TryGrowForInput(eventBuf.Len() + len(tail)) {
						eventBuf.Write(tail)
					} else {
						skippingOversized = true
						isFirstEvent = false
						if err := flushOversizedStart(tail); err != nil {
							return true, err
						}
					}
					break
				}
				seg := chunk[cursor:end]
				cursor = end
				if skippingOversized {
					skippingOversized = false
					oversizedTail = appendSampleTail(oversizedTail, seg)
					retireSampledRPCIDs(remaining, string(oversizedHead), string(oversizedTail))
					oversizedHead = nil
					oversizedTail = nil
					if err := writeAndFlush(seg, false); err != nil {
						return true, err
					}
				} else if !resv.TryGrowForInput(eventBuf.Len() + len(seg)) {
					isFirstEvent = false
					if err := flushOversizedStart(seg); err != nil {
						return true, err
					}
					retireSampledRPCIDs(remaining, string(oversizedHead), string(oversizedTail))
					oversizedHead = nil
					oversizedTail = nil
				} else {
					var assembled []byte
					if eventBuf.Len() == 0 {
						assembled = seg
					} else {
						eventBuf.Write(seg)
						assembled = append([]byte(nil), eventBuf.Bytes()...)
						eventBuf.Reset()
					}
					if err := flushEvent(assembled); err != nil {
						return true, err
					}
				}
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return true, readErr
		}
	}

	if !skippingOversized && eventBuf.Len() > 0 {
		if err := flushEvent(eventBuf.Bytes()); err != nil {
			return true, err
		}
		eventBuf.Reset()
	}
	return true, nil
}

func normalizeSSEEvent(raw []byte, remaining map[string]bool, stripBOM bool) []byte {
	if len(remaining) == 0 {
		return raw
	}
	text := string(raw)
	hadBOM := stripBOM && strings.HasPrefix(text, "\uFEFF")
	if hadBOM {
		text = strings.TrimPrefix(text, "\uFEFF")
	}
	sep, bodyText := splitSSESeparator(text)
	trailingNL := ""
	if sep == "" {
		switch {
		case strings.HasSuffix(bodyText, "\r\n"):
			trailingNL = "\r\n"
			bodyText = strings.TrimSuffix(bodyText, "\r\n")
		case strings.HasSuffix(bodyText, "\n"):
			trailingNL = "\n"
			bodyText = strings.TrimSuffix(bodyText, "\n")
		case strings.HasSuffix(bodyText, "\r"):
			trailingNL = "\r"
			bodyText = strings.TrimSuffix(bodyText, "\r")
		}
	}
	lineEnding := "\n"
	if strings.HasPrefix(sep, "\r\n") || trailingNL == "\r\n" {
		lineEnding = "\r\n"
	} else if strings.HasPrefix(sep, "\r") || trailingNL == "\r" {
		lineEnding = "\r"
	}

	lines := splitSSELines(bodyText)
	var dataLines []string
	var otherLines []string
	for _, line := range lines {
		if strings.HasPrefix(line, "data:") {
			val := line[5:]
			if strings.HasPrefix(val, " ") {
				val = val[1:]
			}
			dataLines = append(dataLines, val)
		} else {
			otherLines = append(otherLines, line)
		}
	}
	if len(dataLines) == 0 {
		return raw
	}
	dataPayload := []byte(strings.Join(dataLines, "\n"))
	var parsed any
	dec := json.NewDecoder(bytes.NewReader(dataPayload))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		return raw
	}
	matched := takeMatchedRPCIDs(parsed, remaining)
	if len(matched) == 0 || !mayNeedSchemaNormalization(raw) {
		return raw
	}
	norm, changed := NormalizeToolsListMessage(parsed, matched)
	if !changed {
		return raw
	}
	encoded, err := json.Marshal(norm)
	if err != nil {
		return raw
	}
	var out strings.Builder
	if hadBOM {
		out.WriteString("\uFEFF")
	}
	for _, l := range otherLines {
		out.WriteString(l)
		out.WriteString(lineEnding)
	}
	out.WriteString("data: ")
	out.Write(encoded)
	if sep != "" {
		out.WriteString(sep)
	} else {
		out.WriteString(trailingNL)
	}
	return []byte(out.String())
}

func splitSSESeparator(text string) (sep, body string) {
	for _, s := range []string{"\r\n\r\n", "\r\n\n", "\n\r\n", "\n\n", "\r\r"} {
		if strings.HasSuffix(text, s) {
			return s, text[:len(text)-len(s)]
		}
	}
	return "", text
}

func splitSSELines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\r' {
			out = append(out, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		} else if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	out = append(out, s[start:])
	return out
}

func takeMatchedRPCIDs(payload any, pending map[string]bool) map[string]bool {
	var entries []any
	if arr, ok := payload.([]any); ok {
		entries = arr
	} else {
		entries = []any{payload}
	}
	matched := make(map[string]bool)
	for _, entry := range entries {
		m, ok := entry.(map[string]any)
		if !ok {
			continue
		}
		if _, hasMethod := m["method"]; hasMethod {
			continue
		}
		if key, ok := canonicalRPCID(m["id"]); ok && pending[key] {
			delete(pending, key)
			matched[key] = true
		}
	}
	return matched
}

func appendSampleTail(prev, chunk []byte) []byte {
	const limit = 512
	if len(chunk) >= limit {
		return append([]byte(nil), chunk[len(chunk)-limit:]...)
	}
	merged := append(prev, chunk...)
	if len(merged) > limit {
		merged = merged[len(merged)-limit:]
	}
	return append([]byte(nil), merged...)
}

func retireSampledRPCIDs(pending map[string]bool, samples ...string) {
	if len(pending) == 0 {
		return
	}
	for _, sample := range samples {
		if sample == "" {
			continue
		}
		for _, idx := range reTopLevelJSONID.FindAllStringSubmatchIndex(sample, -1) {
			before := strings.TrimRight(sample[:idx[0]], " \t\r\n")
			if before != "" {
				prev := before[len(before)-1]
				if prev != '{' && prev != ',' {
					continue
				}
			}
			after := strings.TrimLeft(sample[idx[1]:], " \t\r\n")
			if after == "" || (after[0] != ',' && after[0] != '}') {
				continue
			}
			if idx[4] >= 0 {
				delete(pending, "n:"+sample[idx[4]:idx[5]])
			} else if idx[2] >= 0 {
				var decoded string
				if json.Unmarshal([]byte(`"`+sample[idx[2]:idx[3]]+`"`), &decoded) == nil {
					delete(pending, "s:"+decoded)
				}
			}
		}
	}
}
