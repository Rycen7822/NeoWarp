package sessions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

func mustJSONLine(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

func appendText(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func TestIncrementalReaderCursorPartialCorruptResetAndFinalRead(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	makeNestedEdit := func(id, file string) map[string]any {
		return map[string]any{
			"message": map[string]any{
				"role": "toolResult",
				"nestedCalls": map[string]any{
					"calls": []any{
						map[string]any{
							"id":     id,
							"name":   "edit",
							"status": "ok",
							"arguments": map[string]any{
								"path":    file,
								"oldText": "before",
								"newText": "after",
							},
						},
					},
				},
			},
		}
	}

	line1 := mustJSONLine(t, makeNestedEdit("n/1", "one.go"))
	appendText(t, path, line1)

	reader := NewTranscriptReader(path, domain.ProviderPi)
	obs, err := reader.Read()
	if err != nil {
		t.Fatalf("first Read: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationChange || obs[0].Change.Path != "one.go" {
		t.Fatalf("first Read obs = %+v", obs)
	}
	offsetAfter1 := reader.Cursor().Offset
	if offsetAfter1 != int64(len(line1)) {
		t.Fatalf("offset = %d, want %d", offsetAfter1, len(line1))
	}

	// Append a partial (unterminated) JSON line: cursor MUST NOT advance!
	line2 := mustJSONLine(t, makeNestedEdit("n/2", "two.go"))
	half := len(line2) / 2
	appendText(t, path, line2[:half])
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("partial Read: %v", err)
	}
	if len(obs) != 0 {
		t.Fatalf("partial Read must emit 0 obs, got %+v", obs)
	}
	if reader.Cursor().Offset != offsetAfter1 {
		t.Fatalf("cursor advanced past partial line: %d != %d", reader.Cursor().Offset, offsetAfter1)
	}

	// Finish the partial line + add a corrupt complete line + a valid line.
	line3 := mustJSONLine(t, makeNestedEdit("n/3", "three.go"))
	appendText(t, path, line2[half:]+"{corrupt json\n"+line3)
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("recovery Read: %v", err)
	}
	if len(obs) != 3 ||
		obs[0].Kind != ObservationChange || obs[0].Change.Path != "two.go" ||
		obs[1].Kind != ObservationIncomplete ||
		obs[2].Kind != ObservationChange || obs[2].Change.Path != "three.go" {
		t.Fatalf("recovery obs = %+v", obs)
	}

	// Truncation/replacement: overwrite file with shorter content -> ObservationReset.
	replaced := mustJSONLine(t, makeNestedEdit("r/1", "reset.go"))
	if err := os.WriteFile(path, []byte(replaced), 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("truncation Read: %v", err)
	}
	if len(obs) != 2 || obs[0].Kind != ObservationReset ||
		obs[1].Kind != ObservationChange || obs[1].Change.Path != "reset.go" {
		t.Fatalf("truncation reset obs = %+v", obs)
	}

	// Atomic inode/file replacement via rename with SAME size -> ObservationReset.
	sameSizeLine := mustJSONLine(t, makeNestedEdit("r/2", "inode.go"))
	if len(sameSizeLine) != len(replaced) {
		t.Fatalf("test fixture expects identical length: %d vs %d", len(sameSizeLine), len(replaced))
	}
	tmpPath := filepath.Join(dir, "replacement.jsonl")
	if err := os.WriteFile(tmpPath, []byte(sameSizeLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatal(err)
	}
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("rename replacement Read: %v", err)
	}
	if len(obs) != 2 || obs[0].Kind != ObservationReset ||
		obs[1].Kind != ObservationChange || obs[1].Change.Path != "inode.go" {
		t.Fatalf("rename reset obs = %+v", obs)
	}

	// FinalRead on close: append a final valid JSON line WITHOUT trailing '\n'.
	finalLine := strings.TrimSuffix(mustJSONLine(t, makeNestedEdit("f/1", "final.go")), "\n")
	appendText(t, path, finalLine)
	obs, err = reader.FinalRead()
	if err != nil {
		t.Fatalf("FinalRead valid EOF: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationChange || obs[0].Change.Path != "final.go" {
		t.Fatalf("FinalRead valid EOF obs = %+v", obs)
	}

	// FinalRead with truncated corrupt JSON at EOF reports ObservationIncomplete.
	appendText(t, path, `{"message":{"role":"toolResult"`)
	obs, err = reader.FinalRead()
	if err != nil {
		t.Fatalf("FinalRead corrupt EOF: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationIncomplete {
		t.Fatalf("FinalRead corrupt EOF obs = %+v, want [Incomplete]", obs)
	}

	// Truncating to empty file resets cleanly to offset 0.
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("truncate-to-empty Read: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationReset || reader.Cursor().Offset != 0 {
		t.Fatalf("truncate-to-empty obs=%+v offset=%d", obs, reader.Cursor().Offset)
	}
	// Idempotent FinalRead on empty/already-drained file emits nothing.
	obs, err = reader.FinalRead()
	if err != nil || len(obs) != 0 {
		t.Fatalf("idempotent FinalRead obs=%+v err=%v", obs, err)
	}
}

func TestMetisActionFusionNestedCallsAndArchiveDedup(t *testing.T) {
	tr := NewToolTracker()

	editArgs := map[string]any{
		"path": "code.go",
		"edits": []any{
			map[string]any{"oldText": "before", "newText": "after"},
		},
	}

	// 1. context-prune-index emits early edit parent/1.
	archive := map[string]any{
		"type":       "custom",
		"customType": "context-prune-index",
		"data": map[string]any{
			"toolCalls": []any{
				map[string]any{
					"toolCallId":       "parent/1",
					"parentToolCallId": "parent",
					"toolName":         "edit",
					"isError":          false,
					"archiveOnly":      true,
					"args":             editArgs,
				},
			},
		},
	}
	gotArchive := tr.Observe(archive, domain.ProviderPi)
	if len(gotArchive) != 1 || gotArchive[0].Path != "code.go" {
		t.Fatalf("archive observe = %+v", gotArchive)
	}

	// 2. Outer toolResult fails (isError: true) yet has nestedCalls parent/1 (dedup!) and parent/2 (new!).
	parent := map[string]any{
		"message": map[string]any{
			"role":       "toolResult",
			"toolCallId": "parent",
			"isError":    true,
			"nestedCalls": map[string]any{
				"complete": false,
				"calls": []any{
					map[string]any{"id": "parent/1", "name": "edit", "status": "ok", "arguments": editArgs},
					map[string]any{"id": "parent/2", "name": "edit", "status": "ok", "arguments": editArgs},
					map[string]any{"id": "parent/3", "name": "edit", "status": "error", "arguments": editArgs},
				},
			},
		},
	}
	gotParent := tr.Observe(parent, domain.ProviderPi)
	if len(gotParent) != 1 || gotParent[0].Path != "code.go" {
		t.Fatalf("nested dedup = %+v, want exactly 1 (parent/2 only)", gotParent)
	}
	if !tr.TakeLimited() {
		t.Fatal("nestedCalls.complete=false must set Limited")
	}
	// Re-observing archive produces zero duplicates.
	if dup := tr.Observe(archive, domain.ProviderPi); len(dup) != 0 {
		t.Fatalf("re-observing archive emitted duplicates: %+v", dup)
	}

	// 3. metisActionFusion: outer then_run failed (isError=true), mutationStatus=success,
	//    even when original edit args exceeded MaxDiffBytes (64 KiB).
	tr.Observe(map[string]any{
		"message": map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{
					"type": "toolCall",
					"id":   "fusion-e",
					"name": "edit",
					"arguments": map[string]any{
						"path":    "fusion.go",
						"oldText": strings.Repeat("x", domain.MaxDiffBytes+4096),
						"newText": "after",
					},
				},
				map[string]any{
					"type": "toolCall",
					"id":   "fusion-w",
					"name": "write",
					"arguments": map[string]any{
						"path":    "doc.md",
						"content": "after",
					},
				},
			},
		},
	}, domain.ProviderPi)

	fusionEdit := tr.Observe(map[string]any{
		"message": map[string]any{
			"role":       "toolResult",
			"toolCallId": "fusion-e",
			"isError":    true,
			"details": map[string]any{
				"patch": "--- a/fusion.go\n+++ b/fusion.go\n@@ -1 +1 @@\n-before\n+after\n",
				"metisActionFusion": map[string]any{
					"version":        float64(1),
					"mutationStatus": "success",
					"command":        map[string]any{"status": "failed"},
				},
			},
		},
	}, domain.ProviderPi)
	if len(fusionEdit) != 1 || fusionEdit[0].Path != "fusion.go" ||
		fusionEdit[0].Diff != "@@ -1 +1 @@\n-before\n+after\n" {
		t.Fatalf("metisActionFusion edit = %+v", fusionEdit)
	}

	fusionWrite := tr.Observe(map[string]any{
		"message": map[string]any{
			"role":       "toolResult",
			"toolCallId": "fusion-w",
			"isError":    true,
			"details": map[string]any{
				"metisActionFusion": map[string]any{
					"version":        float64(1),
					"mutationStatus": "success",
				},
				"metisWriteDiff": map[string]any{
					"kind": "update",
					"rows": []any{
						map[string]any{"kind": "remove", "content": "old"},
						map[string]any{"kind": "add", "content": "new"},
					},
				},
			},
		},
	}, domain.ProviderPi)
	if len(fusionWrite) != 1 || fusionWrite[0].Path != "doc.md" ||
		fusionWrite[0].Additions != 1 || fusionWrite[0].Deletions != 1 {
		t.Fatalf("metisWriteDiff = %+v", fusionWrite)
	}

	// 4. Legacy Pi diff with padded line numbers + firstChangedLine.
	tr.Observe(map[string]any{
		"message": map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{"type": "toolCall", "id": "pi-old", "name": "edit", "arguments": map[string]any{"path": "old.go"}},
			},
		},
	}, domain.ProviderPi)
	legacy := tr.Observe(map[string]any{
		"message": map[string]any{
			"role":       "toolResult",
			"toolCallId": "pi-old",
			"isError":    false,
			"details": map[string]any{
				"firstChangedLine": float64(10),
				"diff":             " 10 context\n-11 old\n+11 new\n ...",
			},
		},
	}, domain.ProviderPi)
	if len(legacy) != 1 || legacy[0].Diff != " context\n-old\n+new\n@@\n" {
		t.Fatalf("legacy pi diff = %+v", legacy)
	}
}

func TestCodexClaudeAndLimits(t *testing.T) {
	tr := NewToolTracker()

	// Claude tool_use + tool_result with structuredPatch and error rejection.
	tr.Observe(map[string]any{
		"message": map[string]any{
			"role": "assistant",
			"content": []any{
				map[string]any{
					"type":  "tool_use",
					"id":    "c-ok",
					"name":  "Edit",
					"input": map[string]any{"file_path": "a.go", "old_string": "a", "new_string": "b"},
				},
				map[string]any{
					"type":  "tool_use",
					"id":    "c-err",
					"name":  "Edit",
					"input": map[string]any{"file_path": "bad.go", "old_string": "a", "new_string": "b"},
				},
			},
		},
	}, domain.ProviderClaude)
	claudeChanges := tr.Observe(map[string]any{
		"message": map[string]any{
			"role": "user",
			"content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "c-ok", "is_error": false},
				map[string]any{"type": "tool_result", "tool_use_id": "c-err", "is_error": true},
			},
		},
		"toolUseResult": map[string]any{
			"structuredPatch": []any{
				map[string]any{
					"oldStart": float64(1), "oldLines": float64(1),
					"newStart": float64(1), "newLines": float64(1),
					"lines": []any{"-a", "+b"},
				},
			},
		},
	}, domain.ProviderClaude)
	if len(claudeChanges) != 1 || claudeChanges[0].Path != "a.go" ||
		claudeChanges[0].Diff != "@@ -1,1 +1,1 @@\n-a\n+b\n" {
		t.Fatalf("claude changes = %+v", claudeChanges)
	}

	// Codex apply_patch with Update + Move to + Add File.
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: old.go",
		"*** Move to: moved.go",
		"@@",
		"-old",
		"+new",
		"*** Add File: added.go",
		"+hello",
		"*** End Patch",
	}, "\n")
	tr.Observe(map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call",
			"call_id": "cx-1",
			"name":    "apply_patch",
			"input":   patch,
		},
	}, domain.ProviderCodex)
	codexOut := tr.Observe(map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "cx-1",
			"output":  `{"output":"Success. Updated 2 files\n","metadata":{"exit_code":0}}`,
		},
	}, domain.ProviderCodex)
	if len(codexOut) != 2 || codexOut[0].Path != "moved.go" || codexOut[1].Path != "added.go" {
		t.Fatalf("codex changes = %+v", codexOut)
	}

	// MaxPending=128 cap sets limited and evicts older pending entries.
	for i := 0; i <= domain.MaxPending; i++ {
		tr.Observe(map[string]any{
			"message": map[string]any{
				"role": "assistant",
				"content": []any{
					map[string]any{
						"type":      "toolCall",
						"id":        strings.Repeat("p", 1) + string(rune('a'+(i%26))) + formatJSONNum(float64(i)),
						"name":      "edit",
						"arguments": map[string]any{"path": "f.go", "oldText": "x", "newText": "y"},
					},
				},
			},
		}, domain.ProviderPi)
	}
	if !tr.TakeLimited() {
		t.Fatal("exceeding MaxPending must set Limited")
	}

	// MaxNestedEdits=1024 FIFO eviction bounds memory.
	for i := 0; i < domain.MaxNestedEdits+5; i++ {
		id := "nest-" + formatJSONNum(float64(i))
		tr.Observe(map[string]any{
			"message": map[string]any{
				"role": "toolResult",
				"nestedCalls": map[string]any{
					"calls": []any{
						map[string]any{
							"id":        id,
							"name":      "edit",
							"status":    "ok",
							"arguments": map[string]any{"path": "n.go", "oldText": "a", "newText": "b"},
						},
					},
				},
			},
		}, domain.ProviderPi)
	}
	if len(tr.nested) != domain.MaxNestedEdits || len(tr.nestedOrder) != domain.MaxNestedEdits {
		t.Fatalf("nested cap = %d/%d, want %d", len(tr.nested), len(tr.nestedOrder), domain.MaxNestedEdits)
	}
}

func TestUserRequestClearsPendingAndInPlaceSameSizeRewriteResets(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "codex.jsonl")

	call := mustJSONLine(t, map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call",
			"call_id": "c1",
			"name":    "apply_patch",
			"input":   "*** Begin Patch\n*** Add File: a.go\n+a\n*** End Patch",
		},
	})
	userMsg := mustJSONLine(t, map[string]any{
		"type":    "event_msg",
		"payload": map[string]any{"type": "user_message", "kind": "plain"},
	})
	out := mustJSONLine(t, map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "c1",
			"output":  "Success.",
		},
	})
	if err := os.WriteFile(path, []byte(call+userMsg+out), 0o644); err != nil {
		t.Fatal(err)
	}
	reader := NewTranscriptReader(path, domain.ProviderCodex)
	obs, err := reader.Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	// UserRequest cleared pending c1 before output arrived, so no Change is emitted.
	if len(obs) != 1 || obs[0].Kind != ObservationRequest {
		t.Fatalf("obs = %+v, want [ObservationRequest]", obs)
	}

	// In-place overwrite with identical byte length & identical mtime must still trigger ObservationReset via header fingerprint!
	infoBefore, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	altCall := mustJSONLine(t, map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call",
			"call_id": "c2",
			"name":    "apply_patch",
			"input":   "*** Begin Patch\n*** Add File: b.go\n+b\n*** End Patch",
		},
	})
	altOut := mustJSONLine(t, map[string]any{
		"payload": map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "c2",
			"output":  "Success.",
		},
	})
	body := altCall + altOut
	// Pad with spaces inside a trailing comment-free JSON line or match length by replacing c1->c2, a->b directly.
	sameLenBody := strings.ReplaceAll(call+userMsg+out, `"c1"`, `"c9"`)
	if len(sameLenBody) != len(call+userMsg+out) {
		t.Fatalf("expected identical length")
	}
	_ = body
	if err := os.WriteFile(path, []byte(sameLenBody), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(path, infoBefore.ModTime(), infoBefore.ModTime())
	obs, err = reader.Read()
	if err != nil {
		t.Fatalf("same-size rewrite Read: %v", err)
	}
	if len(obs) != 2 || obs[0].Kind != ObservationReset || obs[1].Kind != ObservationRequest {
		t.Fatalf("same-size rewrite obs = %+v, want [Reset, Request]", obs)
	}
}
