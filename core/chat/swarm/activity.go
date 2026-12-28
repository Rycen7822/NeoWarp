package swarm

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const workerTailReadBytes = 64 << 10

var (
	workerTailBufPool = sync.Pool{
		New: func() any {
			b := make([]byte, workerTailReadBytes+4096)
			return &b
		},
	}
	plannerRespKeyBytes = []byte("PLANNER_RESPONSE")
	toolCallsKeyBytes   = []byte("tool_calls")
)

// ReadWorkerLatestActivity inspects only the trailing bytes of a worker's
// transcript.jsonl to derive a concise live status line without full file scans.
func ReadWorkerLatestActivity(appDataRoot, workerConvID string) string {
	path, ok := resolveWorkerTranscriptFile(appDataRoot, workerConvID)
	if !ok {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil || info.IsDir() || info.Size() == 0 {
		return ""
	}
	start := max(int64(0), info.Size()-workerTailReadBytes)
	bp := workerTailBufPool.Get().(*[]byte)
	defer workerTailBufPool.Put(bp)
	raw := *bp
	want := min(int(info.Size()-start), len(raw))
	n, rerr := f.ReadAt(raw[:want], start)
	if n == 0 || (rerr != nil && rerr != io.EOF) {
		return ""
	}
	buf := raw[:n]
	if start > 0 {
		if nl := bytes.IndexByte(buf, '\n'); nl >= 0 {
			buf = buf[nl+1:]
		}
	}

	for len(buf) > 0 {
		nl := bytes.LastIndexByte(buf, '\n')
		var line []byte
		if nl < 0 {
			line = buf
			buf = nil
		} else {
			line = buf[nl+1:]
			buf = buf[:nl]
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		if act := extractActivityFromRecord(line); act != "" {
			return act
		}
	}
	return ""
}

func resolveWorkerTranscriptFile(appDataRoot, workerConvID string) (string, bool) {
	root := strings.TrimSpace(appDataRoot)
	id := strings.TrimSpace(workerConvID)
	if root == "" || !isSafeIDSegment(id) {
		return "", false
	}
	brainRoot := filepath.Clean(filepath.Join(root, "brain"))
	cand := filepath.Clean(filepath.Join(brainRoot, id, ".system_generated", "logs", "transcript.jsonl"))
	if !pathguard.IsStrictlyWithinRoot(brainRoot, cand) {
		return "", false
	}
	info, err := os.Lstat(cand)
	if err != nil || !info.Mode().IsRegular() {
		return "", false
	}
	return cand, true
}

func extractActivityFromRecord(line []byte) string {
	if !bytes.Contains(line, plannerRespKeyBytes) || !bytes.Contains(line, toolCallsKeyBytes) {
		return ""
	}
	var rec struct {
		Type      string `json:"type"`
		ToolCalls []struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"tool_calls"`
	}
	if json.Unmarshal(line, &rec) != nil || rec.Type != "PLANNER_RESPONSE" || len(rec.ToolCalls) == 0 {
		return ""
	}
	for i := len(rec.ToolCalls) - 1; i >= 0; i-- {
		tc := rec.ToolCalls[i]
		name := strings.ToLower(strings.TrimSpace(tc.Name))
		if name == "swarm_wait" || name == "read_board" || name == "update_steps" {
			continue
		}
		if label := formatToolActivity(name, tc.Args); label != "" {
			return truncateRunes(label, 88)
		}
	}
	tc := rec.ToolCalls[len(rec.ToolCalls)-1]
	return truncateRunes(formatToolActivity(strings.ToLower(strings.TrimSpace(tc.Name)), tc.Args), 88)
}

func formatToolActivity(name string, args map[string]any) string {
	argStr := func(keys ...string) string {
		for _, k := range keys {
			if raw, ok := args[k]; ok {
				if s := unquoteArgString(raw); s != "" {
					return s
				}
			}
		}
		return ""
	}
	switch name {
	case "update_focus":
		return argStr("focus", "Focus")
	case "read_file":
		if p := argStr("Path", "path", "file_path"); p != "" {
			return "Read " + crossPlatformBase(p)
		}
		return "Read file"
	case "write_file":
		if p := argStr("Path", "path", "file_path"); p != "" {
			return "Write " + crossPlatformBase(p)
		}
		return "Write file"
	case "edit_file":
		if p := argStr("Path", "path", "file_path"); p != "" {
			return "Edit " + crossPlatformBase(p)
		}
		return "Edit file"
	case "run_command":
		if s := argStr("toolSummary", "tool_summary", "ToolSummary"); s != "" {
			return s
		}
		if c := argStr("CommandLine", "command", "command_line"); c != "" {
			return "Run " + firstLine(c)
		}
		return "Run command"
	case "search_web":
		if q := argStr("query", "Query"); q != "" {
			return "Search " + q
		}
		return "Search web"
	case "post_message":
		return "Post to board"
	case "read_board":
		return "Read board"
	case "swarm_wait":
		return "Waiting on board"
	case "swarm":
		act := strings.ToLower(argStr("action", "Action"))
		workerName := argStr("name", "Name")
		switch act {
		case "add":
			if workerName != "" {
				return "Spawned subagent " + workerName
			}
			return "Spawned subagent"
		case "kill":
			if workerName != "" {
				return "Killed subagent " + workerName
			}
			return "Killed subagent"
		default:
			if act != "" {
				return "Swarm " + act
			}
			return "Swarm"
		}
	default:
		if name == "" {
			return ""
		}
		return name
	}
}

func unquoteArgString(v any) string {
	s, ok := v.(string)
	if !ok {
		return ""
	}
	trimmed := strings.TrimSpace(s)
	if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var out string
		if json.Unmarshal([]byte(trimmed), &out) == nil {
			return strings.TrimSpace(out)
		}
	}
	return trimmed
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if idx := strings.IndexAny(s, "\r\n"); idx >= 0 {
		return strings.TrimSpace(s[:idx])
	}
	return s
}

func truncateRunes(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || len(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes-1]) + "…"
}

func crossPlatformBase(raw string) string {
	norm := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(raw), `\`, "/"), "/")
	if norm == "" {
		return ""
	}
	return path.Base(norm)
}
