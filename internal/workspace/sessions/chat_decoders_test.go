package sessions

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPiActiveBranchCollectorBranchingAndCompaction(t *testing.T) {
	col := NewPiActiveBranchCollector()
	lines := []string{
		`{"type":"session","version":2,"id":"pi-s1","cwd":"/repo","timestamp":"2026-12-18T00:00:00Z"}`,
		`{"id":"m1","parentId":null,"type":"message","timestamp":"2026-12-18T00:00:01Z","message":{"role":"system","content":"hidden system"}}`,
		`{"id":"m2","parentId":"m1","type":"message","timestamp":"2026-12-18T00:00:02Z","message":{"role":"user","content":"first question"}}`,
		`{"id":"m3","parentId":"m2","type":"message","timestamp":"2026-12-18T00:00:03Z",` +
			`"message":{"role":"assistant","content":[{"type":"text","text":"abandoned answer"}]}}`,
		`{"id":"m4","parentId":"m2","type":"message","timestamp":"2026-12-18T00:00:04Z",` +
			`"message":{"role":"assistant","content":[{"type":"text","text":"kept answer"}]}}`,
		`{"id":"c1","parentId":"m4","type":"compaction","firstKeptEntryId":"m4","summary":"compacted earlier context","timestamp":"2026-12-18T00:00:05Z"}`,
		`{"id":"m5","parentId":"c1","type":"message","timestamp":"2026-12-18T00:00:06Z","message":{"role":"user","content":"follow up"}}`,
	}
	for i, line := range lines {
		if err := col.Record(line, fmt.Sprintf("f:%d", i), int64(i*10)); err != nil {
			t.Fatalf("Record[%d]: %v", i, err)
		}
	}
	msgs, err := col.ActiveMessages()
	if err != nil {
		t.Fatalf("ActiveMessages: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("got %d messages (%+v), want 3 [compaction, kept answer, follow up]", len(msgs), msgs)
	}
	if msgs[0].Role != ChatRoleSystem || msgs[0].Blocks[0].Text != "compacted earlier context" {
		t.Fatalf("msgs[0] = %+v, want compaction summary", msgs[0])
	}
	if msgs[1].ID != "m4" || msgs[1].Blocks[0].Text != "kept answer" {
		t.Fatalf("msgs[1] = %+v, want kept answer m4", msgs[1])
	}
	if msgs[2].ID != "m5" || msgs[2].Blocks[0].Text != "follow up" {
		t.Fatalf("msgs[2] = %+v, want follow up m5", msgs[2])
	}

	dupCol := NewPiActiveBranchCollector()
	_ = dupCol.Record(`{"type":"session","version":2}`, "s", 0)
	_ = dupCol.Record(`{"id":"a","parentId":null,"type":"message","message":{"role":"user","content":"hi"}}`, "f1", 1)
	dupLine := `{"id":"a","parentId":null,"type":"message","message":{"role":"user","content":"dup"}}`
	if err := dupCol.Record(dupLine, "f2", 2); !errors.Is(err, ErrPiDuplicateBranchID) {
		t.Fatalf("dup err = %v, want ErrPiDuplicateBranchID", err)
	}

	v1Col := NewPiActiveBranchCollector()
	_ = v1Col.Record(`{"type":"session","version":1}`, "s", 0)
	_ = v1Col.Record(`{"type":"message","message":{"role":"user","content":"v1 prompt"}}`, "f1", 10)
	_ = v1Col.Record(`{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"v1 reply"}]}}`, "f2", 20)
	v1Msgs, err := v1Col.ActiveMessages()
	if err != nil || len(v1Msgs) != 2 || v1Msgs[0].Blocks[0].Text != "v1 prompt" || v1Msgs[1].Blocks[0].Text != "v1 reply" {
		t.Fatalf("v1 active messages = %+v err=%v", v1Msgs, err)
	}
}

func TestAntigravityDecoderAndDiscovery(t *testing.T) {
	userLine := `{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT",` +
		`"created_at":"2026-12-18T01:00:00Z",` +
		`"content":"<USER_REQUEST>\n[NeoWarp: context note]\nFix the bug\n</USER_REQUEST>\n` +
		`<ADDITIONAL_METADATA>ignored </USER_REQUEST></ADDITIONAL_METADATA>"}`
	uMsg := DecodeAntigravityLine(userLine, "fb")
	if uMsg == nil || uMsg.ID != "step:3" || uMsg.Role != ChatRoleUser || len(uMsg.Blocks) != 1 || uMsg.Blocks[0].Text != "Fix the bug" {
		t.Fatalf("agy user msg = %+v", uMsg)
	}

	replyLine := `{"step_index":"4","source":"MODEL","type":"PLANNER_RESPONSE",` +
		`"model":"gemini-3-pro","created_at":"2026-12-18T01:00:05Z","content":"Done fixing."}`
	aMsg := DecodeAntigravityLine(replyLine, "fb")
	if aMsg == nil || aMsg.ID != "step:4" || aMsg.Role != ChatRoleAssistant ||
		aMsg.Model != "gemini-3-pro" || aMsg.Blocks[0].Text != "Done fixing." {
		t.Fatalf("agy assistant msg = %+v", aMsg)
	}

	if sys := DecodeAntigravityLine(`{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"ignore"}`, "fb"); sys != nil {
		t.Fatalf("expected nil for SYSTEM_MESSAGE, got %+v", sys)
	}

	root := t.TempDir()
	logsDir := filepath.Join(root, "brain", "conv-42", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
	if err := os.WriteFile(fullPath, []byte(userLine+"\n"+replyLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	found, ok := DiscoverAntigravityTranscript(root, "conv-42")
	if !ok || found != fullPath {
		t.Fatalf("DiscoverAntigravityTranscript = (%q, %v), want %q", found, ok, fullPath)
	}
	if gotID := AntigravityConversationIDFromPath(fullPath); gotID != "conv-42" {
		t.Fatalf("AntigravityConversationIDFromPath = %q, want conv-42", gotID)
	}

	outsideLogs := filepath.Join(root, "outside", ".system_generated", "logs")
	if err := os.MkdirAll(outsideLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideLogs, "transcript_full.jsonl"), []byte(userLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, badID := range []string{"../outside", `..\outside`, ".", "..", "a/b", `a\b`, "C:outside", "conv\x00x", "conv\nx", ""} {
		if p, ok := DiscoverAntigravityTranscript(root, badID); ok {
			t.Fatalf("DiscoverAntigravityTranscript(%q) unexpectedly succeeded with %q", badID, p)
		}
	}
}

func TestMultiAgentDecodersAndStreamingLimits(t *testing.T) {
	codexLine := `{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z",` +
		`"payload":{"type":"user_message","message":"hello codex"}}`
	codexUser := DecodeCodexLine(codexLine, "fb")
	if codexUser == nil || codexUser.Role != ChatRoleUser || codexUser.Blocks[0].Text != "hello codex" {
		t.Fatalf("codex user = %+v", codexUser)
	}
	claudeLine := `{"type":"assistant","uuid":"u1","timestamp":"2026-12-18T01:00:01Z",` +
		`"message":{"role":"assistant","content":[{"type":"text","text":"hello claude"}]}}`
	claudeReply := DecodeClaudeLine(claudeLine, "fb")
	if claudeReply == nil || claudeReply.ID != "u1" || claudeReply.Role != ChatRoleAssistant {
		t.Fatalf("claude reply = %+v", claudeReply)
	}
	copilotUser := DecodeCopilotLine(`{"type":"user.message","id":"cp1","data":{"content":"hello copilot"}}`, "fb")
	if copilotUser == nil || copilotUser.Role != ChatRoleUser || copilotUser.Blocks[0].Text != "hello copilot" {
		t.Fatalf("copilot user = %+v", copilotUser)
	}
	grokReply := DecodeGrokLine(`{"role":"assistant","message":{"content":"hello grok"}}`, "fb")
	if grokReply == nil || grokReply.Role != ChatRoleAssistant || grokReply.Blocks[0].Text != "hello grok" {
		t.Fatalf("grok reply = %+v", grokReply)
	}
	if ChatDecoderForAgent("agy") == nil || ChatDecoderForAgent("pi") == nil || ChatDecoderForAgent("codex") == nil {
		t.Fatal("expected decoders for agy, pi, codex")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "stream.jsonl")
	var sb strings.Builder
	for i := 0; i < 45; i++ {
		fmt.Fprintf(&sb, `{"type":"event_msg","payload":{"type":"user_message","message":"msg-%d"}}`+"\n", i)
	}
	oversized := `{"type":"event_msg","payload":{"type":"user_message","message":"` + strings.Repeat("x", MaxTranscriptRecordBytes+64) + `"}}` + "\n"
	sb.WriteString(oversized)
	sb.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"after-oversize"}}` + "\n")
	if err := os.WriteFile(path, []byte(sb.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	reader := NewIncrementalChatReader(path, DecodeCodexLine, MaxTranscriptRecordBytes, DefaultAppendBatchLimit)
	var batchSizes []int
	rem, err := reader.ReadAppends(func(b []ChatMessage) {
		batchSizes = append(batchSizes, len(b))
	})
	if err != nil {
		t.Fatalf("ReadAppends: %v", err)
	}
	if len(batchSizes) != 1 || batchSizes[0] != 40 || len(rem) != 6 {
		t.Fatalf("batchSizes=%v rem=%d, want [40] and 6", batchSizes, len(rem))
	}
	if reader.OversizedDropped() != 1 {
		t.Fatalf("OversizedDropped = %d, want 1", reader.OversizedDropped())
	}

	tail, err := ReadTranscriptTail(path, 5, DecodeCodexLine, false, 0)
	if err != nil {
		t.Fatalf("ReadTranscriptTail: %v", err)
	}
	if len(tail.Messages) != 5 || !tail.HasMore || tail.OversizedDropped != 1 {
		t.Fatalf("tail = len=%d hasMore=%v oversized=%d", len(tail.Messages), tail.HasMore, tail.OversizedDropped)
	}
	if tail.Messages[4].Blocks[0].Text != "after-oversize" {
		t.Fatalf("last tail msg = %+v", tail.Messages[4])
	}

	v1, err := ReadFileVersion(path)
	if err != nil {
		t.Fatalf("ReadFileVersion: %v", err)
	}
	fp1, err := BoundaryFingerprint(path, reader.Offset())
	if err != nil {
		t.Fatalf("BoundaryFingerprint: %v", err)
	}
	if idCh, rep := DetectFileReplacement(v1, &v1, reader.Offset(), reader.Boundary(), fp1); idCh || rep {
		t.Fatalf("unchanged file reported replacement: idCh=%v rep=%v", idCh, rep)
	}
	if _, rep := DetectFileReplacement(v1, &v1, reader.Offset(), reader.Boundary(), "AAAA"); !rep {
		t.Fatal("64-byte boundary mismatch must trigger replacement")
	}
	smaller := v1
	smaller.Size = reader.Offset() - 10
	if _, rep := DetectFileReplacement(smaller, &v1, reader.Offset(), reader.Boundary(), fp1); !rep {
		t.Fatal("size rollback must trigger replacement")
	}
}

func TestAntigravityTruncatedFieldsFallbackToFullTranscript(t *testing.T) {
	root := t.TempDir()
	logsDir := filepath.Join(root, "brain", "conv-trunc", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	compactLine := `{"step_index":71,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-3-pro",` +
		`"created_at":"2026-12-20T01:00:05Z","content":"Short preview...","truncated_fields":["content"]}`
	fullBody := "Full complete answer with all markdown tables and links."
	fullLine := `{"step_index":71,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-3-pro",` +
		`"created_at":"2026-12-20T01:00:05Z","content":"` + fullBody + `"}`

	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
	if err := os.WriteFile(compactPath, []byte(compactLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	fallbackDecoder := NewAntigravityLineDecoderForFile(compactPath)
	if msg := fallbackDecoder(compactLine, "fb"); msg == nil || msg.Blocks[0].Text != "Short preview..." {
		t.Fatalf("missing full file must gracefully fall back to compact line, got %+v", msg)
	}

	if err := os.WriteFile(fullPath, []byte(fullLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if resolved, ok := AntigravityFullTranscriptPath(compactPath); !ok || resolved != fullPath {
		t.Fatalf("AntigravityFullTranscriptPath = (%q, %v), want %q", resolved, ok, fullPath)
	}
	if msg, ok := ResolveAntigravityFullStep(compactPath, "71"); !ok || msg == nil || msg.Blocks[0].Text != fullBody {
		t.Fatalf("ResolveAntigravityFullStep = (%+v, %v), want full body", msg, ok)
	}

	enriched := NewAntigravityLineDecoderForFile(compactPath)
	got := enriched(compactLine, "fb")
	if got == nil || got.ID != "step:71" || got.Blocks[0].Text != fullBody {
		t.Fatalf("NewAntigravityLineDecoderForFile failed to enrich truncated content: %+v", got)
	}
}
