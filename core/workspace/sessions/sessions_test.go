package sessions

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/domain"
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

	toolCallLine := `{"step_index":6,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-4-neon-high",` +
		`"input_tokens":1200,"cache_read_tokens":800,"output_tokens":95,"thinking":"Check file first",` +
		`"tool_calls":[{"name":"read_file","args":{"Path":"\"d:\\\\dev\\\\server.go\""}}]}`
	tcMsg := DecodeAntigravityLine(toolCallLine, "fb")
	if tcMsg == nil || tcMsg.Role != ChatRoleAssistant || len(tcMsg.Blocks) != 2 {
		t.Fatalf("agy planner tool_calls msg = %+v", tcMsg)
	}
	if tcMsg.Blocks[0].Presentation != "thinking" || tcMsg.Blocks[0].Text != "Check file first" {
		t.Fatalf("expected thinking block, got %+v", tcMsg.Blocks[0])
	}
	if tcMsg.Blocks[1].Type != ChatBlockToolCall || tcMsg.Blocks[1].Name != "read_file" {
		t.Fatalf("expected read_file tool call block, got %+v", tcMsg.Blocks[1])
	}
	if tcMsg.Usage == nil || tcMsg.Usage.InputTokens != 1200 || tcMsg.Usage.CacheReadInputTokens != 800 || tcMsg.Usage.OutputTokens != 95 {
		t.Fatalf("unexpected usage: %+v", tcMsg.Usage)
	}

	genericLine := `{"step_index":7,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":1,` +
		`"content":"Created At: 2026-12-25T17:41:46+08:00\nCompleted At: 2026-12-25T17:41:50+08:00\nboom failed"}`
	genMsg := DecodeAntigravityLine(genericLine, "fb")
	if genMsg == nil || genMsg.Role != ChatRoleTool || len(genMsg.Blocks) != 1 || !genMsg.Blocks[0].IsError || genMsg.Blocks[0].Output != "boom failed" {
		t.Fatalf("agy generic msg = %+v", genMsg)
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

func TestDiscoverCopilotGrokAndOpenCodeTranscripts(t *testing.T) {
	root := t.TempDir()

	cpFile := filepath.Join(root, "copilot", "session-state", "cp-sess-1", "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(cpFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cpFile, []byte(`{"type":"user.message","id":"u1","data":{"content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := DiscoverCopilotTranscript(filepath.Join(root, "copilot"), "cp-sess-1"); !ok || got != cpFile {
		t.Fatalf("DiscoverCopilotTranscript = (%q, %v), want %q", got, ok, cpFile)
	}
	if p, ok := DiscoverCopilotTranscript(filepath.Join(root, "copilot"), "../escape"); ok {
		t.Fatalf("DiscoverCopilotTranscript traversal succeeded: %q", p)
	}

	grokFile := filepath.Join(root, "grok", "sessions", "proj-hash-1", "gk-sess-1", "chat_history.jsonl")
	if err := os.MkdirAll(filepath.Dir(grokFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(grokFile, []byte(`{"role":"user","message":{"content":"hi grok"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := DiscoverGrokTranscript(filepath.Join(root, "grok"), "gk-sess-1"); !ok || got != grokFile {
		t.Fatalf("DiscoverGrokTranscript = (%q, %v), want %q", got, ok, grokFile)
	}
	if p, ok := DiscoverGrokTranscript(filepath.Join(root, "grok"), `..\escape`); ok {
		t.Fatalf("DiscoverGrokTranscript traversal succeeded: %q", p)
	}

	ocFile := filepath.Join(root, "opencode", "sessions", "oc-sess-1.jsonl")
	if err := os.MkdirAll(filepath.Dir(ocFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ocFile, []byte(`{"id":"m1","role":"user","text":"hi oc"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, ok := DiscoverOpenCodeTranscript(filepath.Join(root, "opencode"), "oc-sess-1"); !ok || got != ocFile {
		t.Fatalf("DiscoverOpenCodeTranscript = (%q, %v), want %q", got, ok, ocFile)
	}
	if p, ok := DiscoverOpenCodeTranscript(filepath.Join(root, "opencode"), "../escape"); ok {
		t.Fatalf("DiscoverOpenCodeTranscript traversal succeeded: %q", p)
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

func boolPtr(b bool) *bool { return &b }

func TestStoreRootResolutionAllProvidersAndFallbacks(t *testing.T) {
	home := t.TempDir()
	workDir := filepath.Join(home, "repo")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}

	codexQ := Query{Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderCodex}
	if got := codexQ.StoreRoot(); !strings.HasSuffix(got, "/.codex/sessions") {
		t.Fatalf("codex default root = %q", got)
	}
	codexEnv := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderCodex,
		Environment: map[string]string{"CODEX_HOME": "~/custom-codex"},
	}
	if got := codexEnv.StoreRoot(); !strings.HasSuffix(got, "/custom-codex/sessions") {
		t.Fatalf("codex CODEX_HOME tilde root = %q", got)
	}

	claudeQ := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderClaude,
		Environment: map[string]string{"CLAUDE_CONFIG_DIR": ".claude-local"},
	}
	if got := filepath.ToSlash(claudeQ.StoreRoot()); !strings.HasSuffix(got, "/repo/.claude-local/projects") {
		t.Fatalf("claude relative CLAUDE_CONFIG_DIR root = %q", got)
	}

	piDirectSessions := Query{
		Host: domain.Host{}, Home: home, Directory: workDir, Provider: domain.ProviderPi,
		Environment: map[string]string{"PI_CODING_AGENT_DIR": filepath.Join(home, "pi-data", "sessions")},
	}
	if got := piDirectSessions.StoreRoot(); strings.HasSuffix(got, "/sessions/sessions") {
		t.Fatalf("pi root duplicated sessions suffix: %q", got)
	}

	appDataHermes := filepath.Join(home, "AppData", "Local", "hermes")
	if err := os.MkdirAll(appDataHermes, 0o755); err != nil {
		t.Fatal(err)
	}
	hermesWin := Query{
		Host: domain.Host{}, Home: home, Directory: workDir,
		Provider: domain.ProviderHermes, WindowsLocal: boolPtr(true),
	}
	if got := hermesWin.StoreRoot(); !strings.HasSuffix(got, "/AppData/Local/hermes/terminal-sessions") {
		t.Fatalf("hermes windows local AppData fallback = %q", got)
	}
	hermesOverride := hermesWin
	hermesOverride.Environment = map[string]string{"HERMES_HOME": filepath.Join(home, "my-hermes")}
	if got := filepath.ToSlash(hermesOverride.StoreRoot()); !strings.HasSuffix(got, "/my-hermes/terminal-sessions") {
		t.Fatalf("hermes override = %q", got)
	}
}

func TestBoundedHeaderDiscoveryLimits128KiBAnd64Lines(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "project")
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	codexDay := filepath.Join(home, ".codex", "sessions", "2026", "12", "12")
	if err := os.MkdirAll(codexDay, 0o755); err != nil {
		t.Fatal(err)
	}

	writeMeta := func(name, id string, paddingLines int) string {
		p := filepath.Join(codexDay, name)
		var b strings.Builder
		for i := 0; i < paddingLines; i++ {
			b.WriteString(`{"type":"noise","seq":1}` + "\n")
		}
		meta, _ := json.Marshal(map[string]any{
			"type": "session_meta",
			"payload": map[string]any{
				"id":        id,
				"cwd":       repo,
				"timestamp": now.Format(time.RFC3339),
			},
		})
		b.Write(meta)
		b.WriteByte('\n')
		b.WriteString(`{"type":"event_msg","blob":"` + strings.Repeat("A", 200<<10) + "\"}\n")
		if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, now, now); err != nil {
			t.Fatal(err)
		}
		return p
	}

	writeMeta("line64.jsonl", "sess-line64", MaxHeaderLines-1)
	writeMeta("line65.jsonl", "sess-line65", MaxHeaderLines)

	q := Query{
		Host:      domain.Host{},
		Home:      home,
		Directory: repo,
		Provider:  domain.ProviderCodex,
		StartedAt: now.Add(-time.Minute),
		Now:       func() time.Time { return now },
	}
	cands, err := DiscoverCandidates(q)
	if err != nil {
		t.Fatalf("DiscoverCandidates: %v", err)
	}
	if len(cands) != 1 || cands[0].ID != "sess-line64" {
		t.Fatalf("candidates = %+v, want only sess-line64", cands)
	}

	oversizePath := filepath.Join(codexDay, "oversize.jsonl")
	oversizeLine := fmt.Sprintf(`{"type":"noise","pad":"%s"}`+"\n", strings.Repeat("Z", MaxHeaderBytes+1024))
	if err := os.WriteFile(oversizePath, []byte(oversizeLine), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(oversizePath, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := DiscoverCandidates(q); !errors.Is(err, ErrHeaderUnresolved) {
		t.Fatalf("oversize header err = %v, want ErrHeaderUnresolved", err)
	}
}

func TestResolveIdentityAndUnboundNeverFallBackToLatest(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "app")
	now := time.Now().UTC().Truncate(time.Second)

	storeDir := filepath.Join(home, ".hermes", "terminal-sessions")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHermes := func(name, id string, ts time.Time) {
		rec, _ := json.Marshal(map[string]any{
			"session_id": id,
			"cwd":        repo,
			"ts":         float64(ts.UnixMilli()) / 1000.0,
		})
		if err := os.WriteFile(filepath.Join(storeDir, name), rec, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeHermes("older.json", "hermes-1", now)
	writeHermes("latest.json", "hermes-latest", now.Add(time.Second))

	q := Query{
		Host:         domain.Host{},
		Home:         home,
		Directory:    repo,
		Provider:     domain.ProviderHermes,
		StartedAt:    now.Add(-time.Second),
		WindowsLocal: boolPtr(false),
	}

	got, err := ResolveDiscoveredIdentity(domain.Identity{ID: "hermes-1"}, q)
	if err != nil || got.ID != "hermes-1" {
		t.Fatalf("exact resolve = %+v err=%v", got, err)
	}

	if _, err := ResolveDiscoveredIdentity(domain.Identity{ID: "nonexistent"}, q); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("missing identity err = %v, want ErrIdentityMissing", err)
	}

	if _, err := DiscoverSingleUnbound(q, nil); !errors.Is(err, domain.ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous unbound err = %v, want ErrAmbiguousIdentity", err)
	}

	single, err := DiscoverSingleUnbound(q, []domain.Identity{{ID: "hermes-1"}})
	if err != nil || single.ID != "hermes-latest" {
		t.Fatalf("single unbound after excluding hermes-1 = %+v err=%v", single, err)
	}
}

func TestLocateTranscriptLegacyPiShortIDAndAmbiguity(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	store := filepath.Join(home, ".pi", "agent", "sessions")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	writePi := func(id string) string {
		p := filepath.Join(store, id+".jsonl")
		rec, _ := json.Marshal(map[string]any{
			"type":      "session",
			"id":        id,
			"cwd":       repo,
			"timestamp": "2026-12-12T01:00:00Z",
		})
		if err := os.WriteFile(p, append(rec, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	first := writePi("a12")
	q := Query{
		Host:      domain.Host{},
		Home:      home,
		Directory: repo,
		Provider:  domain.ProviderPi,
	}

	got, err := LocateTranscript(q, domain.Identity{ID: "a1"})
	if err != nil {
		t.Fatalf("unique Pi short ID failed: %v", err)
	}
	if !q.Host.SamePath(got, first) {
		t.Fatalf("got transcript %q, want %q", got, first)
	}

	writePi("a123")
	if _, err := LocateTranscript(q, domain.Identity{ID: "a1"}); !errors.Is(err, domain.ErrAmbiguousIdentity) {
		t.Fatalf("ambiguous Pi short ID err = %v, want ErrAmbiguousIdentity", err)
	}

	exact, err := LocateTranscript(q, domain.Identity{ID: "a12"})
	if err != nil || !q.Host.SamePath(exact, first) {
		t.Fatalf("exact Pi ID with longer prefix sibling: got=%q err=%v", exact, err)
	}

	if _, err := LocateTranscript(q, domain.Identity{ID: "zzz"}); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("missing Pi ID err = %v, want ErrIdentityMissing", err)
	}

	claudeDir := filepath.Join(home, ".claude", "projects")
	encoded := discoveryScopes(Query{Host: domain.Host{}, Home: home, Directory: repo, Provider: domain.ProviderClaude}, claudeDir)[0]
	if err := os.MkdirAll(encoded, 0o755); err != nil {
		t.Fatal(err)
	}
	cRec, _ := json.Marshal(map[string]any{
		"sessionId": "claude-full-id",
		"cwd":       repo,
		"timestamp": "2026-12-12T01:00:00Z",
	})
	if err := os.WriteFile(filepath.Join(encoded, "s.jsonl"), append(cRec, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeQ := Query{Host: domain.Host{}, Home: home, Directory: repo, Provider: domain.ProviderClaude}
	if _, err := LocateTranscript(claudeQ, domain.Identity{ID: "claude-full"}); !errors.Is(err, domain.ErrIdentityMissing) {
		t.Fatalf("claude prefix match err = %v, want ErrIdentityMissing", err)
	}
}

type fakeWSLMapper struct {
	rootDir string
}

func (m fakeWSLMapper) ToNative(p string) (string, error) {
	return filepath.Join(m.rootDir, filepath.FromSlash(strings.TrimPrefix(p, "/"))), nil
}

func (m fakeWSLMapper) ToLinux(p string) (string, error) { return p, nil }
func (m fakeWSLMapper) ClipboardForm(p string) string    { return p }

func TestWSLDiscoveryWithInjectedPathMapper(t *testing.T) {
	wslFS := t.TempDir()
	now := time.Now().UTC().Truncate(time.Second)
	store := filepath.Join(wslFS, "home", "me", ".pi", "agent", "sessions", "--home-me-repo--")
	if err := os.MkdirAll(store, 0o755); err != nil {
		t.Fatal(err)
	}
	rec, _ := json.Marshal(map[string]any{
		"type":      "session",
		"id":        "wsl-pi-99",
		"cwd":       "/home/me/repo",
		"timestamp": now.Format(time.RFC3339),
	})
	file := filepath.Join(store, "wsl-pi-99.jsonl")
	if err := os.WriteFile(file, append(rec, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	q := Query{
		Host:       domain.Host{Distro: "Ubuntu-24.04"},
		Home:       "/home/me",
		Directory:  "/home/me/repo",
		Provider:   domain.ProviderPi,
		StartedAt:  now.Add(-time.Second),
		PathMapper: fakeWSLMapper{rootDir: wslFS},
	}
	got, err := ResolveDiscoveredIdentity(domain.Identity{ID: "wsl-pi-99"}, q)
	if err != nil {
		t.Fatalf("WSL discovery failed: %v", err)
	}
	wantTranscript := "/home/me/.pi/agent/sessions/--home-me-repo--/wsl-pi-99.jsonl"
	if got.ID != "wsl-pi-99" || got.Transcript != wantTranscript {
		t.Fatalf("WSL identity = %+v, want transcript %q", got, wantTranscript)
	}
}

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

	finalLine := strings.TrimSuffix(mustJSONLine(t, makeNestedEdit("f/1", "final.go")), "\n")
	appendText(t, path, finalLine)
	obs, err = reader.FinalRead()
	if err != nil {
		t.Fatalf("FinalRead valid EOF: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationChange || obs[0].Change.Path != "final.go" {
		t.Fatalf("FinalRead valid EOF obs = %+v", obs)
	}

	appendText(t, path, `{"message":{"role":"toolResult"`)
	obs, err = reader.FinalRead()
	if err != nil {
		t.Fatalf("FinalRead corrupt EOF: %v", err)
	}
	if len(obs) != 1 || obs[0].Kind != ObservationIncomplete {
		t.Fatalf("FinalRead corrupt EOF obs = %+v, want [Incomplete]", obs)
	}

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
	if dup := tr.Observe(archive, domain.ProviderPi); len(dup) != 0 {
		t.Fatalf("re-observing archive emitted duplicates: %+v", dup)
	}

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
	if len(obs) != 1 || obs[0].Kind != ObservationRequest {
		t.Fatalf("obs = %+v, want [ObservationRequest]", obs)
	}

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

func TestDiscoverSessionMetasExtractsTitlesSkipsCorruptAndScopesWorkspace(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(t.TempDir(), "NeoWarp")
	otherWS := filepath.Join(t.TempDir(), "OtherRepo")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}

	codexDayDir := filepath.Join(home, ".codex", "sessions", "2027", "01", "02")
	if err := os.MkdirAll(codexDayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	codexBody := strings.Join([]string{
		mustJSONLine(t, map[string]any{
			"type": "session_meta",
			"payload": map[string]any{
				"id":        "codex-1",
				"cwd":       ws,
				"timestamp": "2027-01-02T01:00:00Z",
			},
		}),
		mustJSONLine(t, map[string]any{
			"type": "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "<environment_context><cwd>x</cwd></environment_context>"},
				},
			},
		}),
		mustJSONLine(t, map[string]any{
			"type": "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "Fix sidebar collapse state"},
				},
			},
		}),
	}, "")
	codexOther := mustJSONLine(t, map[string]any{
		"type": "session_meta",
		"payload": map[string]any{
			"id":        "codex-other",
			"cwd":       otherWS,
			"timestamp": "2027-01-02T01:05:00Z",
		},
	})
	if err := os.WriteFile(filepath.Join(codexDayDir, "rollout-1.jsonl"), []byte(codexBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDayDir, "rollout-other.jsonl"), []byte(codexOther), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDayDir, "corrupt.jsonl"), []byte("{not-json\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	codexMetas, err := DiscoverSessionMetas(Query{
		Host:      domain.Host{},
		Directory: ws,
		Home:      home,
		Provider:  domain.ProviderCodex,
	}, 20)
	if err != nil {
		t.Fatalf("DiscoverSessionMetas(codex): %v", err)
	}
	if len(codexMetas) != 1 || codexMetas[0].ID != "codex-1" || codexMetas[0].Title != "Fix sidebar collapse state" {
		t.Fatalf("unexpected codex metas: %+v", codexMetas)
	}

	claudeScope := discoveryScopes(Query{
		Host:      domain.Host{},
		Directory: ws,
		Home:      home,
		Provider:  domain.ProviderClaude,
	}, filepath.Join(home, ".claude", "projects"))[0]
	if err := os.MkdirAll(claudeScope, 0o755); err != nil {
		t.Fatal(err)
	}
	claudeBody := strings.Join([]string{
		mustJSONLine(t, map[string]any{
			"type":      "user",
			"sessionId": "claude-1",
			"cwd":       ws,
			"timestamp": "2027-01-02T01:10:00Z",
			"message":   map[string]any{"role": "user", "content": "Refactor worktree menu"},
		}),
		mustJSONLine(t, map[string]any{
			"type":        "custom-title",
			"sessionId":   "claude-1",
			"customTitle": "Worktree Context Menu",
		}),
	}, "")
	if err := os.WriteFile(filepath.Join(claudeScope, "claude-1.jsonl"), []byte(claudeBody), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeMetas, err := DiscoverSessionMetas(Query{
		Host:      domain.Host{},
		Directory: ws,
		Home:      home,
		Provider:  domain.ProviderClaude,
	}, 20)
	if err != nil {
		t.Fatalf("DiscoverSessionMetas(claude): %v", err)
	}
	if len(claudeMetas) != 1 || claudeMetas[0].ID != "claude-1" ||
		claudeMetas[0].Title != "Worktree Context Menu" || claudeMetas[0].Preview != "Refactor worktree menu" {
		t.Fatalf("unexpected claude metas: %+v", claudeMetas)
	}

	piDir := filepath.Join(home, ".pi", "agent", "sessions", "proj")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	piBody := strings.Join([]string{
		mustJSONLine(t, map[string]any{
			"type":      "session",
			"id":        "pi-1",
			"cwd":       ws,
			"timestamp": "2027-01-02T01:15:00Z",
		}),
		mustJSONLine(t, map[string]any{
			"type":      "message",
			"id":        "m1",
			"timestamp": "2027-01-02T01:15:01Z",
			"message": map[string]any{
				"role":    "user",
				"content": []map[string]any{{"type": "text", "text": "Inspect pi transcript"}},
			},
		}),
		mustJSONLine(t, map[string]any{
			"type":      "session_info",
			"id":        "si1",
			"timestamp": "2027-01-02T01:16:00Z",
			"name":      "Pi Audit Session",
		}),
	}, "")
	if err := os.WriteFile(filepath.Join(piDir, "2027-pi-1.jsonl"), []byte(piBody), 0o600); err != nil {
		t.Fatal(err)
	}
	piMetas, err := DiscoverSessionMetas(Query{
		Host:      domain.Host{},
		Directory: ws,
		Home:      home,
		Provider:  domain.ProviderPi,
	}, 20)
	if err != nil {
		t.Fatalf("DiscoverSessionMetas(pi): %v", err)
	}
	if len(piMetas) != 1 || piMetas[0].ID != "pi-1" ||
		piMetas[0].Title != "Pi Audit Session" || piMetas[0].Preview != "Inspect pi transcript" ||
		!strings.HasSuffix(piMetas[0].Transcript, "2027-pi-1.jsonl") {
		t.Fatalf("unexpected pi metas: %+v", piMetas)
	}
}
