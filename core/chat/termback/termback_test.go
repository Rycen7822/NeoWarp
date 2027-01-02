package termback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/core/workspace"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/core/workspace/sessions"
)

func TestAgentKeyRulesNeverDoubleEscapeClaudeOrCodex(t *testing.T) {
	for _, agent := range []string{"claude", "openclaude", "codex", "pi", "agy", "antigravity", "copilot", "grok"} {
		if StopSendsSecondEscape(agent) {
			t.Fatalf("%s must NEVER send second Escape", agent)
		}
		seq := StopKeySequence(agent)
		if len(seq) != 1 || seq[0] != EscapeKey {
			t.Fatalf("%s StopKeySequence = %q, want single Escape", agent, seq)
		}
		if got := ApprovalAcceptKey(agent); got != "1" {
			t.Fatalf("%s ApprovalAcceptKey = %q, want '1'", agent, got)
		}
	}
	for _, oc := range []string{"opencode", "opencode2", "zcode"} {
		if !StopSendsSecondEscape(oc) {
			t.Fatalf("%s must send second Escape", oc)
		}
		seq := StopKeySequence(oc)
		if len(seq) != 2 || seq[0] != EscapeKey || seq[1] != EscapeKey {
			t.Fatalf("%s StopKeySequence = %q, want two Escapes", oc, seq)
		}
		if got := ApprovalAcceptKey(oc); got != EnterKey {
			t.Fatalf("%s ApprovalAcceptKey = %q, want CR", oc, got)
		}
	}
}

func TestWSLSafetyGuardsStoppedDistroAndNoCrossBoundaryFallback(t *testing.T) {
	ctx := context.Background()
	stoppedCalls := 0
	stoppedChecker := WSLRunningCheckerFunc(func(_ context.Context, distro string) (bool, error) {
		stoppedCalls++
		return false, nil
	})

	wslFile := `\\wsl$\Ubuntu-24.04\home\me\.codex\sessions\s1.jsonl`
	if !wspath.IsWSLUNC(wslFile) {
		t.Fatal("expected IsWSLUNC=true")
	}
	if err := GuardWSLPath(ctx, wslFile, stoppedChecker); !errors.Is(err, ErrWSLDistroStopped) {
		t.Fatalf("GuardWSLPath err = %v, want ErrWSLDistroStopped", err)
	}
	if stoppedCalls != 1 {
		t.Fatalf("expected 1 running check, got %d", stoppedCalls)
	}

	w, err := NewWatcher(WatchConfig{
		Agent:      "codex",
		FilePath:   wslFile,
		WSLChecker: stoppedChecker,
	})
	if err != nil {
		t.Fatalf("NewWatcher WSL: %v", err)
	}
	if w.ReconciliationEnabled() {
		t.Fatal("1s reconciliation timer MUST be disabled on WSL paths")
	}
	unavailableCalled := false
	w.cfg.Callbacks.OnUnavailable = func(err error) {
		if errors.Is(err, ErrWSLDistroStopped) {
			unavailableCalled = true
		}
	}
	if err := w.DrainNow(ctx); !errors.Is(err, ErrWSLDistroStopped) || !unavailableCalled {
		t.Fatalf("stopped WSL drain err=%v unavailable=%v, want ErrWSLDistroStopped", err, unavailableCalled)
	}

	hostHome := t.TempDir()
	hostRepo := filepath.Join(hostHome, "repo")
	hostSessions := filepath.Join(hostHome, ".pi", "agent", "sessions")
	if err := os.MkdirAll(hostSessions, 0o755); err != nil {
		t.Fatal(err)
	}
	hostFile := filepath.Join(hostSessions, "s-cross.jsonl")
	hostMeta := `{"type":"session","id":"s-cross","cwd":"` +
		strings.ReplaceAll(hostRepo, `\`, `\\`) + `","timestamp":"2026-12-18T00:00:00Z"}` + "\n"
	if err := os.WriteFile(hostFile, []byte(hostMeta), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveTranscriptPath(ctx, ResolveOptions{
		Agent:      "pi",
		SessionID:  "s-cross",
		CWD:        hostRepo,
		Home:       hostHome,
		WSLDistro:  "Ubuntu-24.04",
		WSLChecker: stoppedChecker,
	})
	if !errors.Is(err, ErrWSLDistroStopped) || got != "" {
		t.Fatalf("WSL lookup crossed to host store! got=%q err=%v", got, err)
	}

	gotHook, err := ResolveTranscriptPath(ctx, ResolveOptions{
		Agent:              "pi",
		SessionID:          "s-cross",
		CWD:                hostRepo,
		Home:               hostHome,
		HookTranscriptPath: wslFile,
		WSLChecker:         stoppedChecker,
	})
	if !errors.Is(err, ErrWSLDistroStopped) || gotHook != "" {
		t.Fatalf("WSL hook path must fail closed and never cross to host store: got=%q err=%v", gotHook, err)
	}

	var bo DiscoveryBackoff
	wantDelays := []time.Duration{500 * time.Millisecond, 5 * time.Second, 30 * time.Second, 30 * time.Second}
	for i, want := range wantDelays {
		if gotD := bo.Next(); gotD != want {
			t.Fatalf("backoff[%d] = %v, want %v", i, gotD, want)
		}
	}
	bo.Reset()
	if gotD := bo.Next(); gotD != 500*time.Millisecond {
		t.Fatalf("after Reset backoff = %v, want 500ms", gotD)
	}
}

func TestWatcherCodexPiAgyReplacementAndBatching(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()

	codexPath := filepath.Join(dir, "codex.jsonl")
	line1 := `{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"alpha"}}` + "\n"
	if err := os.WriteFile(codexPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}
	var snapshots, appends, replaces int
	var lastMsgs []sessions.ChatMessage
	w, err := NewWatcher(WatchConfig{
		Agent:    "codex",
		FilePath: codexPath,
		Callbacks: WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) {
				snapshots++
				lastMsgs = msgs
			},
			OnAppend: func(msgs []sessions.ChatMessage) {
				appends += len(msgs)
				lastMsgs = msgs
			},
			OnReplace: func(msgs []sessions.ChatMessage, _ bool, _ int64) {
				replaces++
				lastMsgs = msgs
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !w.ReconciliationEnabled() {
		t.Fatal("local watcher must enable 1s reconciliation")
	}
	if err := w.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if snapshots != 1 || len(lastMsgs) != 1 || lastMsgs[0].Blocks[0].Text != "alpha" {
		t.Fatalf("initial snapshot = count=%d msgs=%+v", snapshots, lastMsgs)
	}

	f, err := os.OpenFile(codexPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 42; i++ {
		_, _ = fmt.Fprintf(f, `{"type":"event_msg","payload":{"type":"agent_message","message":"r-%d"}}`+"\n", i)
	}
	_ = f.Close()
	if err := w.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if appends != 42 {
		t.Fatalf("appends = %d, want 42", appends)
	}

	replacedLine := `{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"omega"}}` + "\n"
	if err := os.WriteFile(codexPath, []byte(replacedLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := w.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if replaces != 1 || len(lastMsgs) != 1 || lastMsgs[0].Blocks[0].Text != "omega" {
		t.Fatalf("size rollback replace = count=%d msgs=%+v", replaces, lastMsgs)
	}

	sameSizeReplacement := `{"type":"event_msg","timestamp":"2026-12-18T01:00:00Z","payload":{"type":"user_message","message":"delta"}}` + "\n"
	if len(sameSizeReplacement) != len(replacedLine) {
		t.Fatal("test fixture requires identical length")
	}
	infoBefore, _ := os.Stat(codexPath)
	if err := os.WriteFile(codexPath, []byte(sameSizeReplacement), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(codexPath, infoBefore.ModTime(), infoBefore.ModTime())
	if err := w.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if replaces != 2 || len(lastMsgs) != 1 || lastMsgs[0].Blocks[0].Text != "delta" {
		t.Fatalf("64B boundary rewrite replace = count=%d msgs=%+v", replaces, lastMsgs)
	}

	piPath := filepath.Join(dir, "pi.jsonl")
	piContent := strings.Join([]string{
		`{"type":"session","version":2,"id":"p1","cwd":"/repo","timestamp":"2026-12-18T00:00:00Z"}`,
		`{"id":"u1","parentId":null,"type":"message","message":{"role":"user","content":"hi pi"}}`,
		`{"id":"a1","parentId":"u1","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"old branch"}]}}`,
		`{"id":"a2","parentId":"u1","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"active branch"}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(piPath, []byte(piContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var piMsgs []sessions.ChatMessage
	piW, err := NewWatcher(WatchConfig{
		Agent:    "pi",
		FilePath: piPath,
		Callbacks: WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) { piMsgs = msgs },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := piW.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if len(piMsgs) != 2 || piMsgs[1].Blocks[0].Text != "active branch" {
		t.Fatalf("pi Path B watcher msgs = %+v, want [hi pi, active branch]", piMsgs)
	}

	piBigPath := filepath.Join(dir, "pi-oversized.jsonl")
	piBigContent := strings.Join([]string{
		`{"type":"session","version":2,"id":"p-big","cwd":"/repo","timestamp":"2026-12-18T00:00:00Z"}`,
		`{"id":"big","parentId":null,"type":"message","message":{"role":"user","content":"` + strings.Repeat("Z", 2048) + `"}}`,
		`{"id":"ok1","parentId":null,"type":"message","message":{"role":"user","content":"after-big"}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(piBigPath, []byte(piBigContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var piBigMsgs []sessions.ChatMessage
	piBigW, err := NewWatcher(WatchConfig{
		Agent:        "pi",
		FilePath:     piBigPath,
		MaxLineBytes: 512,
		Callbacks: WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) { piBigMsgs = msgs },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := piBigW.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if len(piBigMsgs) != 1 || piBigMsgs[0].Blocks[0].Text != "after-big" {
		t.Fatalf("pi oversized bounded drop msgs = %+v, want [after-big]", piBigMsgs)
	}

	agyPath := filepath.Join(dir, "transcript_full.jsonl")
	agyContent := strings.Join([]string{
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>hi agy</USER_REQUEST>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","model":"gemini-3-pro","content":"hello from agy"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(agyPath, []byte(agyContent), 0o600); err != nil {
		t.Fatal(err)
	}
	var agyMsgs []sessions.ChatMessage
	agyW, err := NewWatcher(WatchConfig{
		Agent:    "agy",
		FilePath: agyPath,
		Callbacks: WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) { agyMsgs = msgs },
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := agyW.DrainNow(ctx); err != nil {
		t.Fatal(err)
	}
	if len(agyMsgs) != 2 || agyMsgs[0].Blocks[0].Text != "hi agy" || agyMsgs[1].Blocks[0].Text != "hello from agy" {
		t.Fatalf("agy Path B watcher msgs = %+v", agyMsgs)
	}
}

func TestAssemblyPriorityTranscriptOverHookOverScrape(t *testing.T) {
	if SourcePriority(sessions.ChatSourceTranscript) != 3 ||
		SourcePriority(sessions.ChatSourceHook) != 2 ||
		SourcePriority(sessions.ChatSourceScrape) != 1 {
		t.Fatal("unexpected source priority ranks")
	}
	res := AssembleSession(AssembleInput{
		Agent:     "codex",
		SessionID: "s-1",
		Sources: AssembleSources{
			Scrape: []sessions.ChatMessage{
				{
					ID: "scrape-1", TurnID: "t-1", Role: sessions.ChatRoleAssistant,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "scrape version"}},
					Source: sessions.ChatSourceScrape,
				},
				{
					ID: "scrape-2", TurnID: "t-2", Role: sessions.ChatRoleAssistant,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "only scrape"}},
					Source: sessions.ChatSourceScrape,
				},
			},
			Hook: []sessions.ChatMessage{
				{
					ID: "hook-1", TurnID: "t-1", Role: sessions.ChatRoleAssistant,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "hook version"}},
					Source: sessions.ChatSourceHook,
				},
				{
					ID: "hook-2", TurnID: "t-2", Role: sessions.ChatRoleAssistant,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "hook beats scrape"}},
					Source: sessions.ChatSourceHook,
				},
			},
			Transcript: []sessions.ChatMessage{
				{
					ID: "tr-1", TurnID: "t-1", Role: sessions.ChatRoleAssistant,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "transcript authoritative"}},
					Source: sessions.ChatSourceTranscript,
				},
			},
		},
	})
	if res.Status != "ready" || len(res.Messages) != 2 {
		t.Fatalf("assembled = %+v, want 2 deduplicated messages", res)
	}
	if res.Messages[0].ID != "tr-1" || res.Messages[0].Source != sessions.ChatSourceTranscript {
		t.Fatalf("expected transcript to win t-1, got %+v", res.Messages[0])
	}
	if res.Messages[1].ID != "hook-2" || res.Messages[1].Source != sessions.ChatSourceHook {
		t.Fatalf("expected hook to win t-2 over scrape, got %+v", res.Messages[1])
	}
}

func TestPTYSendQueueSerializationCancelClearAndAgentKeys(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var writes []string
	bodyWritten := make(chan struct{}, 4)

	q := NewPTYSendQueue(PTYWriterFunc(func(_ context.Context, _ string, data string) error {
		mu.Lock()
		writes = append(writes, data)
		mu.Unlock()
		if strings.Contains(data, "cancel-me") {
			bodyWritten <- struct{}{}
		}
		return nil
	}), 5*time.Millisecond, 15*time.Millisecond)

	emptyClear := ""
	h1 := q.EnqueueMessage(ctx, "pty-1", "line1\nline2", SendOptions{ClearInput: &emptyClear})
	h2 := q.EnqueueMessage(ctx, "pty-1", "second", SendOptions{ClearInput: &emptyClear})

	out1, err1 := h1.Wait()
	out2, err2 := h2.Wait()
	if err1 != nil || out1 != OutcomeSubmitted || err2 != nil || out2 != OutcomeSubmitted {
		t.Fatalf("outcomes = (%v,%v) (%v,%v)", out1, err1, out2, err2)
	}

	mu.Lock()
	gotWrites := append([]string(nil), writes...)
	writes = nil
	mu.Unlock()

	wantFirst := BracketedPasteStart + "line1\rline2" + BracketedPasteEnd
	if len(gotWrites) != 4 || gotWrites[0] != wantFirst || gotWrites[1] != EnterKey ||
		gotWrites[2] != "second" || gotWrites[3] != EnterKey {
		t.Fatalf("serialized writes = %q, want [%q, CR, \"second\", CR]", gotWrites, wantFirst)
	}

	hCancel := q.EnqueueMessage(ctx, "pty-1", "cancel-me", SendOptions{
		ClearInput:  nil,
		SubmitDelay: 200 * time.Millisecond,
	})
	<-bodyWritten
	hCancel.Cancel(false)
	outC, _ := hCancel.Wait()
	if outC != OutcomeNotSubmitted {
		t.Fatalf("cancelled outcome = %v, want not-submitted", outC)
	}
	mu.Lock()
	cancelWrites := append([]string(nil), writes...)
	writes = nil
	mu.Unlock()
	if len(cancelWrites) == 0 || cancelWrites[len(cancelWrites)-1] != BuildClearInput(MaxClearInputLines) {
		t.Fatalf("cancel after body must clear leftover input, writes=%q", cancelWrites)
	}

	if err := q.SendStop(ctx, "pty-1", "codex"); err != nil {
		t.Fatal(err)
	}
	if err := q.SendStop(ctx, "pty-1", "claude"); err != nil {
		t.Fatal(err)
	}
	if err := q.SendStop(ctx, "pty-1", "opencode"); err != nil {
		t.Fatal(err)
	}
	if err := q.SendApproval(ctx, "pty-1", "codex"); err != nil {
		t.Fatal(err)
	}
	if err := q.SendApproval(ctx, "pty-1", "opencode"); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	keyWrites := append([]string(nil), writes...)
	mu.Unlock()
	wantKeys := []string{EscapeKey, EscapeKey, EscapeKey, EscapeKey, "1", EnterKey}
	if len(keyWrites) != len(wantKeys) {
		t.Fatalf("keyWrites = %q, want %q", keyWrites, wantKeys)
	}
	for i := range wantKeys {
		if keyWrites[i] != wantKeys[i] {
			t.Fatalf("keyWrites[%d] = %q, want %q", i, keyWrites[i], wantKeys[i])
		}
	}

	mu.Lock()
	writes = nil
	mu.Unlock()
	hStop := q.EnqueueMessage(ctx, "pty-1", "cancel-me-stop", SendOptions{
		ClearInput:  nil,
		SubmitDelay: 250 * time.Millisecond,
	})
	<-bodyWritten
	if err := q.SendStop(ctx, "pty-1", "codex"); err != nil {
		t.Fatal(err)
	}
	_, _ = hStop.Wait()
	mu.Lock()
	stopSeq := append([]string(nil), writes...)
	mu.Unlock()
	if len(stopSeq) < 2 || stopSeq[len(stopSeq)-2] != BuildClearInput(MaxClearInputLines) || stopSeq[len(stopSeq)-1] != EscapeKey {
		t.Fatalf("SendStop must wait for clear write before Esc: %q", stopSeq)
	}

	mu.Lock()
	writes = nil
	mu.Unlock()
	hEmptyClear := q.EnqueueMessage(ctx, "pty-1", "cancel-me-empty-clear", SendOptions{
		ClearInput:  &emptyClear,
		SubmitDelay: 200 * time.Millisecond,
	})
	<-bodyWritten
	hEmptyClear.Cancel(false)
	_, _ = hEmptyClear.Wait()
	mu.Lock()
	emptyClearWrites := append([]string(nil), writes...)
	writes = nil
	mu.Unlock()
	if len(emptyClearWrites) != 2 || emptyClearWrites[1] != BuildClearInput(MaxClearInputLines) {
		t.Fatalf("Cancel(false) with ClearInput='' must clear pasted draft: %q", emptyClearWrites)
	}

	hBurst := q.EnqueueMessage(ctx, "pty-1", "active-burst", SendOptions{
		ClearInput:  &emptyClear,
		SubmitDelay: 40 * time.Millisecond,
	})
	approvalDone := make(chan error, 1)
	go func() {
		time.Sleep(10 * time.Millisecond)
		approvalDone <- q.SendApproval(ctx, "pty-1", "codex")
	}()
	if _, err := hBurst.Wait(); err != nil {
		t.Fatalf("burst wait: %v", err)
	}
	if err := <-approvalDone; err != nil {
		t.Fatalf("SendApproval: %v", err)
	}
	mu.Lock()
	serialized := append([]string(nil), writes...)
	mu.Unlock()
	if len(serialized) != 3 || serialized[0] != "active-burst" || serialized[1] != EnterKey || serialized[2] != "1" {
		t.Fatalf("SendApproval interleaved with active burst: %q", serialized)
	}
}

func TestPTYSendQueueMidChainCancelPreservesExclusiveSerialization(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var writes []string
	h1Pasted := make(chan struct{}, 1)

	q := NewPTYSendQueue(PTYWriterFunc(func(_ context.Context, _ string, data string) error {
		mu.Lock()
		writes = append(writes, data)
		mu.Unlock()
		if data == "first-msg" {
			h1Pasted <- struct{}{}
		}
		return nil
	}), 5*time.Millisecond, 60*time.Millisecond)

	h1 := q.EnqueueMessage(ctx, "pty-mid", "first-msg", SendOptions{SubmitDelay: 80 * time.Millisecond})
	h2 := q.EnqueueMessage(ctx, "pty-mid", "second-msg", SendOptions{SubmitDelay: 10 * time.Millisecond})
	h3 := q.EnqueueMessage(ctx, "pty-mid", "third-msg", SendOptions{SubmitDelay: 10 * time.Millisecond})

	<-h1Pasted
	h2.Cancel(false)

	out2, err2 := h2.Wait()
	if err2 != nil || out2 != OutcomeNotSubmitted {
		t.Fatalf("cancelled h2 = (%v, %v), want (not-submitted, nil)", out2, err2)
	}
	out1, err1 := h1.Wait()
	out3, err3 := h3.Wait()
	if err1 != nil || out1 != OutcomeSubmitted || err3 != nil || out3 != OutcomeSubmitted {
		t.Fatalf("outcomes h1=(%v,%v) h3=(%v,%v)", out1, err1, out3, err3)
	}

	mu.Lock()
	got := append([]string(nil), writes...)
	mu.Unlock()
	clr := BuildClearInput(MaxClearInputLines)
	want := []string{clr, "first-msg", EnterKey, clr, "third-msg", EnterKey}
	if len(got) != len(want) {
		t.Fatalf("writes = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("writes[%d] = %q, want %q (all=%q)", i, got[i], want[i], got)
		}
	}

	mu.Lock()
	writes = nil
	mu.Unlock()
	hSlow := q.EnqueueMessage(ctx, "pty-mid", "first-msg", SendOptions{SubmitDelay: 80 * time.Millisecond})
	<-h1Pasted
	cancelCtx, cancel := context.WithCancel(ctx)
	approvalErr := make(chan error, 1)
	go func() {
		approvalErr <- q.SendApproval(cancelCtx, "pty-mid", "codex")
	}()
	hAfter := q.EnqueueMessage(ctx, "pty-mid", "after-approval", SendOptions{SubmitDelay: 10 * time.Millisecond})
	cancel()
	if err := <-approvalErr; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled SendApproval err = %v, want context.Canceled", err)
	}
	if out, err := hSlow.Wait(); err != nil || out != OutcomeSubmitted {
		t.Fatalf("hSlow = (%v, %v)", out, err)
	}
	if out, err := hAfter.Wait(); err != nil || out != OutcomeSubmitted {
		t.Fatalf("hAfter = (%v, %v)", out, err)
	}
	mu.Lock()
	got2 := append([]string(nil), writes...)
	mu.Unlock()
	want2 := []string{clr, "first-msg", EnterKey, clr, "after-approval", EnterKey}
	if len(got2) != len(want2) {
		t.Fatalf("after cancelled approval writes = %q, want %q", got2, want2)
	}
	for i := range want2 {
		if got2[i] != want2[i] {
			t.Fatalf("after cancelled approval writes[%d] = %q, want %q", i, got2[i], want2[i])
		}
	}
}

func TestAssembleSessionPreservesSameTurnRolesAndDeterministicOrder(t *testing.T) {
	roleRes := AssembleSession(AssembleInput{
		Agent:     "codex",
		SessionID: "s-roles",
		Sources: AssembleSources{
			Transcript: []sessions.ChatMessage{
				{
					ID: "tr-u1", TurnID: "t1", Role: sessions.ChatRoleUser,
					HasTimestamp: true, TimestampMs: 100,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "prompt"}},
				},
			},
			Hook: []sessions.ChatMessage{
				{
					ID: "hk-a1", TurnID: "t1", Role: sessions.ChatRoleAssistant,
					HasTimestamp: true, TimestampMs: 200,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "reply"}},
				},
			},
			Scrape: []sessions.ChatMessage{
				{
					ID: "sc-a1", TurnID: "t1", Role: sessions.ChatRoleAssistant,
					HasTimestamp: true, TimestampMs: 200,
					Blocks: []sessions.ChatBlock{{Type: sessions.ChatBlockText, Text: "scrape"}},
				},
			},
		},
	})
	if len(roleRes.Messages) != 2 || roleRes.Messages[0].ID != "tr-u1" || roleRes.Messages[1].ID != "hk-a1" {
		t.Fatalf("same-turn cross-source roles = %+v, want [tr-u1, hk-a1]", roleRes.Messages)
	}

	sortInput := AssembleInput{
		Agent:     "codex",
		SessionID: "s-sort",
		Sources: AssembleSources{
			Transcript: []sessions.ChatMessage{
				{ID: "m-ts200", TurnID: "t1", Role: sessions.ChatRoleUser, HasTimestamp: true, TimestampMs: 200},
			},
			Hook: []sessions.ChatMessage{
				{ID: "m-nots", TurnID: "t2", Role: sessions.ChatRoleAssistant, HasTimestamp: false},
			},
			Scrape: []sessions.ChatMessage{
				{ID: "m-ts100", TurnID: "t3", Role: sessions.ChatRoleAssistant, HasTimestamp: true, TimestampMs: 100},
			},
		},
	}
	first := AssembleSession(sortInput)
	wantOrder := []string{"m-ts100", "m-ts200", "m-nots"}
	for iter := 0; iter < 50; iter++ {
		got := AssembleSession(sortInput)
		if len(got.Messages) != len(wantOrder) {
			t.Fatalf("iter %d len = %d, want %d", iter, len(got.Messages), len(wantOrder))
		}
		for i, wantID := range wantOrder {
			if got.Messages[i].ID != wantID || got.Messages[i].ID != first.Messages[i].ID {
				t.Fatalf("iter %d nondeterministic order: got=%+v want=%v", iter, got.Messages, wantOrder)
			}
		}
	}
}

type stubWSLPathMapper struct {
	root string
}

func (m stubWSLPathMapper) ToNative(p string) (string, error) {
	rel := strings.TrimPrefix(strings.ReplaceAll(p, `\`, "/"), "/")
	return filepath.Join(m.root, filepath.FromSlash(rel)), nil
}

func (m stubWSLPathMapper) ToLinux(p string) (string, error) { return p, nil }
func (m stubWSLPathMapper) ClipboardForm(p string) string    { return p }

var _ workspace.PathMapper = stubWSLPathMapper{}

func TestResolveTranscriptPathStaleWSLHookFallsBackToSameDistroStore(t *testing.T) {
	ctx := context.Background()
	wslRoot := t.TempDir()
	agyRoot := filepath.Join(wslRoot, "home", "u", ".gemini", "antigravity")
	logDir := filepath.Join(agyRoot, "brain", "sess-wsl-1", ".system_generated", "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wantTranscript := filepath.Join(logDir, "transcript_full.jsonl")
	if err := os.WriteFile(wantTranscript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	runningChecker := WSLRunningCheckerFunc(func(_ context.Context, distro string) (bool, error) {
		return distro == "Ubuntu", nil
	})
	got, err := ResolveTranscriptPath(ctx, ResolveOptions{
		Agent:              "antigravity",
		SessionID:          "sess-wsl-1",
		HookTranscriptPath: "/home/u/does-not-exist.jsonl",
		WSLDistro:          "Ubuntu",
		WSLChecker:         runningChecker,
		PathMapper:         stubWSLPathMapper{root: wslRoot},
		AntigravityRootDir: "/home/u/.gemini/antigravity",
	})
	if err != nil || got != wantTranscript {
		t.Fatalf("stale WSL hook fallback = (%q, %v), want (%q, nil)", got, err, wantTranscript)
	}

	hostGot, hostErr := ResolveTranscriptPath(ctx, ResolveOptions{
		Agent:              "antigravity",
		SessionID:          "sess-wsl-1",
		HookTranscriptPath: `\\wsl.localhost\Ubuntu\home\u\does-not-exist.jsonl`,
		WSLChecker:         runningChecker,
		AntigravityRootDir: agyRoot,
	})
	if hostErr != nil || hostGot != "" {
		t.Fatalf("host lookup with WSL hook must not cross boundary: got=(%q, %v)", hostGot, hostErr)
	}
}

func TestWatcherAntigravityUsesFullTranscriptDecoder(t *testing.T) {
	dir := t.TempDir()
	shortPath := filepath.Join(dir, "transcript.jsonl")
	fullPath := filepath.Join(dir, "transcript_full.jsonl")
	shortLine := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"TRUNC","truncated_fields":["content"]}` + "\n"
	fullLine := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"FULL_BODY"}` + "\n"
	if err := os.WriteFile(shortPath, []byte(shortLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fullPath, []byte(fullLine), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []sessions.ChatMessage
	w, err := NewWatcher(WatchConfig{
		Agent:    "antigravity",
		FilePath: shortPath,
		Callbacks: WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) {
				got = append(got, msgs...)
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.DrainNow(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0].Blocks) != 1 || got[0].Blocks[0].Text != "FULL_BODY" {
		t.Fatalf("expected enriched full transcript text, got %+v", got)
	}
}

func TestWatcherReconciliationBackoffResetsOnAppend(t *testing.T) {
	dir := t.TempDir()
	codexPath := filepath.Join(dir, "backoff.jsonl")
	line1 := `{"type":"event_msg","payload":{"type":"user_message","message":"init"}}` + "\n"
	if err := os.WriteFile(codexPath, []byte(line1), 0o600); err != nil {
		t.Fatal(err)
	}

	wShort, err := NewWatcher(WatchConfig{
		Agent:                  "codex",
		FilePath:               codexPath,
		ReconciliationInterval: 25 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if wShort.cfg.MaxReconciliationInterval != 25*time.Millisecond {
		t.Fatalf("short test interval max = %v, want 25ms", wShort.cfg.MaxReconciliationInterval)
	}

	wDef, err := NewWatcher(WatchConfig{Agent: "codex", FilePath: codexPath})
	if err != nil {
		t.Fatal(err)
	}
	if wDef.cfg.MaxReconciliationInterval != DefaultMaxReconciliationInterval {
		t.Fatalf("default max reconciliation = %v, want %v", wDef.cfg.MaxReconciliationInterval, DefaultMaxReconciliationInterval)
	}

	appendCh := make(chan string, 4)
	w, err := NewWatcher(WatchConfig{
		Agent:                     "codex",
		FilePath:                  codexPath,
		Debounce:                  5 * time.Millisecond,
		MaxWait:                   15 * time.Millisecond,
		ReconciliationInterval:    15 * time.Millisecond,
		MaxReconciliationInterval: 60 * time.Millisecond,
		Callbacks: WatchCallbacks{
			OnAppend: func(msgs []sessions.ChatMessage) {
				for _, m := range msgs {
					if len(m.Blocks) > 0 {
						appendCh <- m.Blocks[0].Text
					}
				}
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := w.Start(ctx); err != nil {
		t.Fatal(err)
	}
	defer w.Close()

	time.Sleep(110 * time.Millisecond)
	f, err := os.OpenFile(codexPath, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"event_msg","payload":{"type":"agent_message","message":"after-backoff"}}` + "\n")
	_ = f.Close()

	select {
	case got := <-appendCh:
		if got != "after-backoff" {
			t.Fatalf("appended text = %q, want after-backoff", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for reconciled append after backoff")
	}
}

func TestResolveTranscriptPathAcceptsPiSessionFilePath(t *testing.T) {
	home := t.TempDir()
	ws := filepath.Join(t.TempDir(), "proj")
	piDir := filepath.Join(home, ".pi", "agent", "sessions", "proj")
	if err := os.MkdirAll(piDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionFile := filepath.Join(piDir, "2027-01-02-pi.jsonl")
	hdr := fmt.Sprintf(`{"type":"session","id":"pi-uuid-1","cwd":%q,"timestamp":"2027-01-02T01:00:00Z"}`+"\n", ws)
	if err := os.WriteFile(sessionFile, []byte(hdr), 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ResolveTranscriptPath(context.Background(), ResolveOptions{
		Agent:     "pi",
		SessionID: filepath.ToSlash(sessionFile),
		CWD:       ws,
		Home:      home,
		HostOnly:  true,
	})
	if err != nil {
		t.Fatalf("ResolveTranscriptPath(pi file path): %v", err)
	}
	if !strings.EqualFold(filepath.Clean(got), filepath.Clean(sessionFile)) {
		t.Fatalf("ResolveTranscriptPath = %q, want %q", got, sessionFile)
	}
}
