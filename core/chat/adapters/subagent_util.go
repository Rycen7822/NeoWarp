package adapters

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
)

// SubagentWatcher deduplicates and cancels per-subagent background watchers.
type SubagentWatcher struct {
	mu      sync.Mutex
	watched map[string]context.CancelFunc
	ctx     context.Context
	cancel  context.CancelFunc
}

func NewSubagentWatcher(parent context.Context) *SubagentWatcher {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithCancel(parent)
	return &SubagentWatcher{
		watched: make(map[string]context.CancelFunc),
		ctx:     ctx,
		cancel:  cancel,
	}
}

func (w *SubagentWatcher) Start(id string, run func(context.Context)) bool {
	if w == nil || run == nil {
		return false
	}
	key := strings.TrimSpace(id)
	if key == "" {
		return false
	}
	w.mu.Lock()
	if _, exists := w.watched[key]; exists || w.ctx.Err() != nil {
		w.mu.Unlock()
		return false
	}
	watchCtx, cancel := context.WithCancel(w.ctx)
	w.watched[key] = cancel
	w.mu.Unlock()

	go func() {
		defer func() {
			cancel()
			w.mu.Lock()
			delete(w.watched, key)
			w.mu.Unlock()
		}()
		run(watchCtx)
	}()
	return true
}

func (w *SubagentWatcher) StopAll() {
	if w == nil {
		return
	}
	w.cancel()
	w.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(w.watched))
	for id, fn := range w.watched {
		cancels = append(cancels, fn)
		delete(w.watched, id)
	}
	w.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

// JSONLTailer incrementally reads newline-terminated JSONL lines without advancing past partial lines.
type JSONLTailer struct {
	Offset       int64
	LineIdx      int
	MaxLineBytes int
}

func (t *JSONLTailer) ReadNewLines(path string, onLine func(lineIdx int, trimmed []byte)) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || info.Size() <= t.Offset {
		return false, err
	}
	if _, err := f.Seek(t.Offset, io.SeekStart); err != nil {
		return false, err
	}
	maxBytes := t.MaxLineBytes
	if maxBytes <= 0 {
		maxBytes = 4 << 20
	}
	r := bufio.NewReaderSize(f, 64*1024)
	progressed := false
	for {
		line, rerr := r.ReadBytes('\n')
		if len(line) > 0 && line[len(line)-1] == '\n' {
			t.Offset += int64(len(line))
			t.LineIdx++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 && len(trimmed) <= maxBytes {
				if onLine != nil {
					onLine(t.LineIdx, trimmed)
				}
				progressed = true
			}
		}
		if rerr != nil {
			break
		}
	}
	return progressed, nil
}

// WalkJSONMaps traverses raw JSON (including nested stringified JSON objects/arrays) up to maxDepth.
func WalkJSONMaps(raw json.RawMessage, maxDepth int, visit func(map[string]any) bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || visit == nil {
		return
	}
	var root any
	if json.Unmarshal(trimmed, &root) != nil {
		return
	}
	var walk func(v any, depth int) bool
	walk = func(v any, depth int) bool {
		if depth > maxDepth || v == nil {
			return true
		}
		switch tv := v.(type) {
		case string:
			s := strings.TrimSpace(tv)
			if strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[") {
				var nested any
				if json.Unmarshal([]byte(s), &nested) == nil {
					return walk(nested, depth+1)
				}
			}
		case []any:
			for _, elem := range tv {
				if !walk(elem, depth+1) {
					return false
				}
			}
		case map[string]any:
			if !visit(tv) {
				return false
			}
			for _, child := range tv {
				if !walk(child, depth+1) {
					return false
				}
			}
		}
		return true
	}
	walk(root, 0)
}

func FirstStringField(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
