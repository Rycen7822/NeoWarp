package swarm

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func writeSwarmFixture(t *testing.T, withPlan bool) (appDataRoot, sessionID string) {
	t.Helper()
	appDataRoot = t.TempDir()
	sessionID = "sess-swarm-1"
	swarmDir := filepath.Join(appDataRoot, "brain", sessionID, ".system_generated", "swarm")
	subDir := filepath.Join(appDataRoot, "brain", sessionID, ".system_generated", "subagents")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	writeFile(filepath.Join(swarmDir, "swarm.json"),
		`{"version":1,"backend":"local","swarm_id":"sess-swarm-1","created_at":"2026-12-25T10:00:00Z"}`)

	writeFile(filepath.Join(swarmDir, "members.json"), `{
  "title": "Pure Go Super-Swarm",
  "members": {
    "coordinator": {
      "conversation_id": "sess-swarm-1",
      "role": "coordinator",
      "phase": "RUNNING",
      "wake_mode": "mentions",
      "last_read_seq": 3,
      "killed": false,
      "model": "gemini-4-neon-xhigh"
    },
    "w3-web": {
      "conversation_id": "conv-w3-web",
      "role": "worker",
      "phase": "RUNNING",
      "wake_mode": "working",
      "workspace_mode": "share",
      "last_read_seq": 4,
      "killed": false,
      "applied_model": "gemini-4-neon-high"
    },
    "merge-shepherd": {
      "conversation_id": "conv-merge",
      "role": "worker",
      "phase": "RUNNING",
      "wake_mode": "mentions",
      "workspace_mode": "inherit",
      "last_read_seq": 4,
      "killed": false,
      "applied_model": "gemini-4-neon-high"
    },
    "old-worker": {
      "conversation_id": "conv-old",
      "role": "worker",
      "phase": "KILLED",
      "wake_mode": "working",
      "killed": true,
      "applied_model": "gemini-4-neon-high"
    }
  }
}`)

	if withPlan {
		writeFile(filepath.Join(swarmDir, "plan.json"), `{
  "goal": {"title": "EverTrace Pure Go", "line": "Clean-room rewrite with full parity."},
  "tasks": {
    "w3-web": "Build embedded net/http WebUI",
    "merge-shepherd": "Merge green worktrees",
    "old-worker": "Bootstrap core schema"
  },
  "threads": [
    {"id": "t-wave3", "title": "Wave 3 Finish", "goal": "Land embedded WebUI.", "tasks": ["w3-web", "merge-shepherd"]}
  ]
}`)
	}

	boardLines := strings.Join([]string{
		`{"seq":1,"agent":"coordinator","text":"@w3-web Build embedded net/http WebUI and tests.","time":"2026-12-25 18:00:05","kind":"brief"}`,
		`{"seq":2,"agent":"coordinator","text":"@merge-shepherd Merge green worktrees.","time":"2026-12-25 18:00:10","kind":"brief"}`,
		`{"seq":3,"agent":"w3-web","text":"@merge-shepherd [ready] branch=swarm-w3-web tests=PASS","time":"2026-12-25 18:05:10"}`,
		`{"seq":4,"agent":"merge-shepherd","text":"@coordinator @all Status broadcast from merge","time":"2026-12-25 18:06:10"}`,
		`{"seq":5,"agent":"old-worker","text":"Final note without any mention","time":"2026-12-25 18:07:10"}`,
	}, "\n") + "\n"
	writeFile(filepath.Join(swarmDir, "board.jsonl"), boardLines)

	writeFile(filepath.Join(subDir, "conv-w3-web.json"),
		`{"conversationId":"conv-w3-web","state":"SUBAGENT_STATE_ALIVE","spawnStepIndex":12,`+
			`"workspaceUris":["file:///D:/work/8eda/swarm-w3-web-f962"]}`)

	workerLog := filepath.Join(appDataRoot, "brain", "conv-w3-web", ".system_generated", "logs", "transcript.jsonl")
	workerLines := strings.Join([]string{
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE",` +
			`"content":"<SYSTEM_MESSAGE>\n[Message] content=Build embedded WebUI\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-high",` +
			`"input_tokens":5000,"cache_read_tokens":2000,"output_tokens":120,"thinking":"Inspecting server",` +
			`"tool_calls":[{"name":"read_file","args":{"Path":"\"D:\\\\repo\\\\server.go\""}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,` +
			`"content":"Created At: 2026-12-25T18:01:00+08:00\nCompleted At: 2026-12-25T18:01:01+08:00\npackage server"}`,
		`{"step_index":3,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-4-neon-high",` +
			`"content":"Finished reading server.go"}`,
	}, "\n") + "\n"
	writeFile(workerLog, workerLines)

	return appDataRoot, sessionID
}

func TestReadSnapshotWithAndWithoutPlanAndWorkerTranscript(t *testing.T) {
	appDataRoot, sid := writeSwarmFixture(t, true)

	snap, err := ReadSnapshot(appDataRoot, sid, 7)
	if err != nil {
		t.Fatalf("ReadSnapshot error: %v", err)
	}
	if !snap.HasSwarm || !snap.HasPlan || snap.Revision != 7 || snap.Status != StatusLive {
		t.Fatalf("unexpected snapshot header: %+v", snap)
	}
	if snap.ActiveCount != 1 || snap.StandingByCount != 1 || snap.RetiredCount != 1 {
		t.Fatalf("unexpected member counts: active=%d standing=%d retired=%d",
			snap.ActiveCount, snap.StandingByCount, snap.RetiredCount)
	}
	if snap.TasksDone != 1 || snap.TasksTotal != 3 || snap.InReviewCount != 1 || snap.OpenThreads != 1 {
		t.Fatalf("unexpected task stats: done=%d total=%d review=%d open=%d",
			snap.TasksDone, snap.TasksTotal, snap.InReviewCount, snap.OpenThreads)
	}
	if snap.AllMentionPosts != 1 || snap.TotalPosts != 5 {
		t.Fatalf("unexpected board counts: posts=%d all=%d", snap.TotalPosts, snap.AllMentionPosts)
	}

	var w3 *Member
	for i := range snap.Members {
		if snap.Members[i].Name == "w3-web" {
			w3 = &snap.Members[i]
		}
	}
	if w3 == nil || w3.CurrentAction != "Read server.go" || !w3.InReview || !strings.Contains(w3.WorkspacePath, "swarm-w3-web-f962") {
		t.Fatalf("unexpected w3-web member: %+v", w3)
	}

	page, err := ReadWorkerTranscript(appDataRoot, "conv-w3-web", -1, 50)
	if err != nil {
		t.Fatalf("ReadWorkerTranscript error: %v", err)
	}
	if len(page.Items) != 5 || page.Usage.InputTokens != 5000 || page.Usage.OutputTokens != 120 {
		t.Fatalf("unexpected worker transcript page: %+v", page)
	}
	if page.Items[0].Kind != "assignment" || page.Items[1].Kind != "thinking" ||
		page.Items[2].Kind != "tool_call" || page.Items[3].Kind != "tool_result" || page.Items[4].Kind != "message" {
		t.Fatalf("unexpected transcript step kinds: %+v", page.Items)
	}

	noPlanRoot, noPlanSID := writeSwarmFixture(t, false)
	fbSnap, err := ReadSnapshot(noPlanRoot, noPlanSID, 1)
	if err != nil {
		t.Fatalf("ReadSnapshot without plan error: %v", err)
	}
	if fbSnap.HasPlan || fbSnap.Goal.Title != "Pure Go Super-Swarm" || len(fbSnap.Threads) != 2 {
		t.Fatalf("unexpected synthesized fallback snapshot: hasPlan=%v goal=%+v threads=%+v",
			fbSnap.HasPlan, fbSnap.Goal, fbSnap.Threads)
	}
}

func TestGraphHiveAndMentionsReplay(t *testing.T) {
	appDataRoot, sid := writeSwarmFixture(t, true)
	snap, err := ReadSnapshot(appDataRoot, sid, 1)
	if err != nil {
		t.Fatal(err)
	}

	hive := BuildHiveGraph(snap, 3)
	if hive.Seq != 3 || len(hive.Cells) != 2 {
		t.Fatalf("unexpected hive graph at seq=3: %+v", hive)
	}
	if !hive.Cells[1].JustSent {
		t.Fatalf("expected Wave 3 cell JustSent at seq=3, got %+v", hive.Cells[1])
	}
	hiveFull := BuildHiveGraph(snap, 5)
	if hiveFull.Seq != 5 || len(hiveFull.Cells) != 3 {
		t.Fatalf("unexpected hive graph at full seq=5: %+v", hiveFull)
	}
	hiveDispatch := BuildHiveGraph(snap, 2)
	if len(hiveDispatch.MessageEdges) == 0 || hiveDispatch.MessageEdges[0].FromMember != "coordinator" {
		t.Fatalf("expected coordinator message edge at seq=2, got %+v", hiveDispatch.MessageEdges)
	}

	mAll := BuildMentionsGraph(snap, GraphOptions{MaxSeq: 5, HideInactive: false, ExpandAll: true})
	if mAll.AllMentionPosts != 1 || len(mAll.Nodes) != 4 {
		t.Fatalf("unexpected mentions graph: %+v", mAll)
	}
	foundNoMention := false
	for _, n := range mAll.Nodes {
		if n.Name == "old-worker" && n.NoMentionPost {
			foundNoMention = true
		}
	}
	if !foundNoMention {
		t.Fatalf("expected old-worker NoMentionPost=true, got %+v", mAll.Nodes)
	}
	foundViaAll := false
	for _, e := range mAll.Edges {
		if e.ViaAll && e.From == "merge-shepherd" {
			foundViaAll = true
		}
	}
	if !foundViaAll {
		t.Fatalf("expected ExpandAll to generate via_all edges, got %+v", mAll.Edges)
	}

	mActiveOnly := BuildMentionsGraph(snap, GraphOptions{MaxSeq: 5, HideInactive: true, ExpandAll: false})
	if len(mActiveOnly.Nodes) != 3 {
		t.Fatalf("HideInactive expected 3 nodes, got %d", len(mActiveOnly.Nodes))
	}
}

func TestResolveSwarmDirRejectsEscapesAndStoppedWSL(t *testing.T) {
	root, sid := writeSwarmFixture(t, false)
	for _, bad := range []string{"../x", `..\x`, "a/b", "", "."} {
		if _, _, ok, _ := ResolveSwarmDir(context.Background(), ResolveOptions{
			ProviderSessionID: bad,
			AppDataDir:        root,
		}); ok {
			t.Fatalf("expected bad session id %q to be rejected", bad)
		}
	}

	dir, appRoot, ok, err := ResolveSwarmDir(context.Background(), ResolveOptions{
		ProviderSessionID: sid,
		AppDataDir:        root,
	})
	if err != nil || !ok || appRoot != root || !strings.HasSuffix(dir, "swarm") {
		t.Fatalf("ResolveSwarmDir valid = (%q, %q, %v, %v)", dir, appRoot, ok, err)
	}

	if _, _, ok, _ := ResolveSwarmDir(context.Background(), ResolveOptions{
		ProviderSessionID: sid,
		WSLDistro:         "Ubuntu",
		WSLHome:           "/home/u",
		WSLChecker:        fakeWSLChecker{running: false},
	}); ok {
		t.Fatalf("expected stopped WSL distro to never probe path")
	}
}

type fakeWSLChecker struct{ running bool }

func (f fakeWSLChecker) IsDistroRunning(context.Context, string) (bool, error) {
	return f.running, nil
}

func TestWatcherDetectsAppendAndStopsCleanly(t *testing.T) {
	root, sid := writeSwarmFixture(t, false)
	var mu sync.Mutex
	var seen []Snapshot
	gotCh := make(chan Snapshot, 8)

	w := NewWatcher(WatcherConfig{
		Resolve: ResolveOptions{
			ProviderSessionID: sid,
			AppDataDir:        root,
		},
		PollInterval: 30 * time.Millisecond,
		OnSnapshot: func(s Snapshot) {
			mu.Lock()
			seen = append(seen, s)
			mu.Unlock()
			select {
			case gotCh <- s:
			default:
			}
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w.Start(ctx)
	defer w.Stop()

	select {
	case first := <-gotCh:
		if first.TotalPosts != 5 {
			t.Fatalf("first snapshot TotalPosts = %d, want 5", first.TotalPosts)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial swarm snapshot")
	}

	boardPath := filepath.Join(root, "brain", sid, ".system_generated", "swarm", "board.jsonl")
	f, err := os.OpenFile(boardPath, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"seq":6,"agent":"w3-web","text":"@coordinator [done] all green","time":"2026-12-25 18:10:00"}` + "\n")
	_ = f.Close()
	w.Nudge()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case s := <-gotCh:
			if s.TotalPosts == 6 && s.Revision >= 2 {
				return
			}
		case <-deadline:
			mu.Lock()
			n := len(seen)
			mu.Unlock()
			t.Fatalf("timed out waiting for appended post snapshot (seen=%d)", n)
		}
	}
}

func TestExtractSwarmRefAndWorkspaceDiscovery(t *testing.T) {
	root, sid := writeSwarmFixture(t, true)
	trPath := filepath.Join(root, "brain", sid, ".system_generated", "logs", "transcript.jsonl")
	gotRoot, gotSID, ok := ExtractSwarmRefFromTranscriptPath(trPath)
	if !ok || gotRoot != root || gotSID != sid {
		t.Fatalf("ExtractSwarmRef = (%q, %q, %v), want (%q, %q, true)", gotRoot, gotSID, ok, root, sid)
	}
	if _, _, bad := ExtractSwarmRefFromTranscriptPath(filepath.Join(root, "brain", "..", ".system_generated", "logs", "transcript.jsonl")); bad {
		t.Fatal("expected traversal transcript path to be rejected")
	}

	gotRoot, gotSID, ok = DiscoverActiveSwarmForWorkspace(context.Background(), WorkspaceDiscoverOptions{
		WorkspaceDir: `D:\work\8eda`,
		AppDataDir:   root,
	})
	if !ok || gotRoot != root || gotSID != sid {
		t.Fatalf("DiscoverActiveSwarmForWorkspace matched = (%q, %q, %v), want (%q, %q, true)", gotRoot, gotSID, ok, root, sid)
	}

	if _, _, ok := DiscoverActiveSwarmForWorkspace(context.Background(), WorkspaceDiscoverOptions{
		WorkspaceDir: `D:\other\project`,
		AppDataDir:   root,
	}); ok {
		t.Fatal("expected unmatched workspace without fallback to return false")
	}

	gotRoot, gotSID, ok = DiscoverActiveSwarmForWorkspace(context.Background(), WorkspaceDiscoverOptions{
		WorkspaceDir:      `D:\other\project`,
		AppDataDir:        root,
		AllowFallbackLive: true,
	})
	if !ok || gotRoot != root || gotSID != sid {
		t.Fatalf("DiscoverActiveSwarmForWorkspace fallback live = (%q, %q, %v), want match", gotRoot, gotSID, ok)
	}

	if _, _, ok := DiscoverActiveSwarmForWorkspace(context.Background(), WorkspaceDiscoverOptions{
		WorkspaceDir: "/home/u/repo",
		WSLDistro:    "Ubuntu",
		WSLHome:      "/home/u",
		WSLChecker:   fakeWSLChecker{running: false},
	}); ok {
		t.Fatal("expected stopped WSL distro to never probe discovery")
	}

	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"agy", true},
		{"GEMINI_DIR=/tmp/g agy --model foo", true},
		{"C:\\tools\\agy.exe /swarm", true},
		{"wsl -d Ubuntu agy", true},
		{"wsl -e agy", true},
		{"wsl -d Ubuntu --exec agy", true},
		{"wsl -d Ubuntu -u alice --exec agy /swarm", true},
		{"wsl -e env FOO=1 agy", true},
		{"wsl -e git status", false},
		{"git status", false},
		{"echo strategy", false},
	} {
		if got := IsAgyCLICommand(tc.cmd); got != tc.want {
			t.Errorf("IsAgyCLICommand(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestResolveSwarmDirWSLNonHomeAppDataAccountHomeAndFallback(t *testing.T) {
	fakeWSLRoot := t.TempDir()
	prevRootFn := wslDistroRootFunc
	wslDistroRootFunc = func(string) string { return fakeWSLRoot }
	t.Cleanup(func() { wslDistroRootFunc = prevRootFn })

	writeMiniSwarm := func(appDataRoot, sid string) {
		t.Helper()
		swarmDir := filepath.Join(appDataRoot, "brain", sid, ".system_generated", "swarm")
		if err := os.MkdirAll(swarmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(swarmDir, "swarm.json"), []byte(`{"version":1}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	customAppData := filepath.Join(fakeWSLRoot, "opt", "custom-agy")
	writeMiniSwarm(customAppData, "sid-appdata")

	acctAppData := filepath.Join(fakeWSLRoot, "workspace", ".gemini", "antigravity-cli")
	writeMiniSwarm(acctAppData, "sid-acct")

	aliceAppData := filepath.Join(fakeWSLRoot, "home", "alice", ".gemini", "antigravity-cli")
	writeMiniSwarm(aliceAppData, "sid-alice")

	rootAppData := filepath.Join(fakeWSLRoot, "root", ".gemini", "antigravity")
	writeMiniSwarm(rootAppData, "sid-root")

	ctx := context.Background()
	running := fakeWSLChecker{running: true}
	stopped := fakeWSLChecker{running: false}

	if _, _, ok, _ := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        "/opt/custom-agy",
		WSLChecker:        stopped,
	}); ok {
		t.Fatal("stopped WSL distro must reject even with explicit AppDataDir")
	}
	if _, _, ok, _ := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        "/opt/custom-agy",
	}); ok {
		t.Fatal("nil WSLChecker must reject WSL resolution")
	}

	if _, gotRoot, ok, err := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        "/opt/custom-agy",
		WSLChecker:        running,
	}); err != nil || !ok || gotRoot != customAppData {
		t.Fatalf("explicit POSIX AppDataDir = (%q, %v, %v), want (%q, true, nil)", gotRoot, ok, err, customAppData)
	}

	if _, gotRoot, ok, err := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        `\\wsl.localhost\Ubuntu\opt\custom-agy`,
		WSLChecker:        running,
	}); err != nil || !ok || gotRoot != customAppData {
		t.Fatalf("explicit matching UNC AppDataDir = (%q, %v, %v), want (%q, true, nil)", gotRoot, ok, err, customAppData)
	}

	if _, _, ok, _ := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        `\\wsl.localhost\Debian\opt\custom-agy`,
		WSLChecker:        running,
	}); ok {
		t.Fatal("mismatched WSL distro UNC AppDataDir must be rejected")
	}

	if _, gotRoot, ok, err := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-acct",
		WSLDistro:         "Ubuntu",
		AccountHome:       "/workspace/.gemini",
		WSLChecker:        running,
	}); err != nil || !ok || gotRoot != acctAppData {
		t.Fatalf("explicit AccountHome without WSLHome = (%q, %v, %v), want (%q, true, nil)", gotRoot, ok, err, acctAppData)
	}

	if _, gotRoot, ok, err := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-alice",
		WSLDistro:         "Ubuntu",
		WSLChecker:        running,
	}); err != nil || !ok || gotRoot != aliceAppData {
		t.Fatalf("fallback /home/<user> without WSLHome = (%q, %v, %v), want (%q, true, nil)", gotRoot, ok, err, aliceAppData)
	}

	if _, gotRoot, ok, err := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-root",
		WSLDistro:         "Ubuntu",
		WSLChecker:        running,
	}); err != nil || !ok || gotRoot != rootAppData {
		t.Fatalf("fallback /root without WSLHome = (%q, %v, %v), want (%q, true, nil)", gotRoot, ok, err, rootAppData)
	}

	if _, _, ok, _ := ResolveSwarmDir(ctx, ResolveOptions{
		ProviderSessionID: "sid-appdata",
		WSLDistro:         "Ubuntu",
		AppDataDir:        "/opt/../opt/custom-agy",
		WSLChecker:        running,
	}); ok {
		t.Fatal("traversal AppDataDir must be rejected")
	}
}

func TestElapsedDurationSecLiveReplayAndEnded(t *testing.T) {
	start := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	snap := Snapshot{
		Status:      StatusLive,
		CreatedAt:   start.Format(time.RFC3339),
		TotalPosts:  3,
		DurationSec: 90,
		Posts: []Post{
			{Seq: 1, UnixSec: start.Add(10 * time.Second).Unix()},
			{Seq: 2, UnixSec: start.Add(45 * time.Second).Unix()},
			{Seq: 3, UnixSec: start.Add(90 * time.Second).Unix()},
		},
	}

	if got := ElapsedDurationSec(snap, 3, true, start.Add(150*time.Second)); got != 150 {
		t.Fatalf("live elapsed = %d, want 150", got)
	}
	if got := ElapsedDurationSec(snap, 2, false, start.Add(150*time.Second)); got != 45 {
		t.Fatalf("replay seq=2 elapsed = %d, want 45", got)
	}
	ended := snap
	ended.Status = StatusDone
	if got := ElapsedDurationSec(ended, 3, true, start.Add(300*time.Second)); got != 90 {
		t.Fatalf("ended elapsed must stay frozen at 90, got %d", got)
	}
}

func TestWatcherAdaptiveIdleBackoffAndCustomInterval(t *testing.T) {
	defaultW := NewWatcher(WatcherConfig{
		Resolve: ResolveOptions{ProviderSessionID: "missing", AppDataDir: t.TempDir()},
	})
	if defaultW.interval != DefaultLocalPollInterval || defaultW.idleInterval != DefaultLocalIdlePollInterval {
		t.Fatalf("default local intervals = (%v, %v)", defaultW.interval, defaultW.idleInterval)
	}
	now := time.Now()
	if got := defaultW.nextPollInterval(now); got != DefaultLocalIdlePollInterval {
		t.Fatalf("missing swarm dir poll interval = %v, want %v", got, DefaultLocalIdlePollInterval)
	}
	defaultW.noteBurst(now)
	if got := defaultW.nextPollInterval(now.Add(time.Second)); got != DefaultLocalPollInterval {
		t.Fatalf("nudged burst interval = %v, want %v", got, DefaultLocalPollInterval)
	}
	if got := defaultW.nextPollInterval(now.Add(defaultSwarmBurstWindow + time.Second)); got != DefaultLocalIdlePollInterval {
		t.Fatalf("post-burst idle interval = %v, want %v", got, DefaultLocalIdlePollInterval)
	}

	defaultW.mu.Lock()
	defaultW.latest = Snapshot{HasSwarm: true, Status: StatusLive, ActiveCount: 1}
	defaultW.mu.Unlock()
	if got := defaultW.nextPollInterval(now.Add(time.Minute)); got != DefaultLocalPollInterval {
		t.Fatalf("live swarm poll interval = %v, want %v", got, DefaultLocalPollInterval)
	}

	defaultW.mu.Lock()
	defaultW.latest = Snapshot{HasSwarm: true, Status: StatusDone, ActiveCount: 0}
	defaultW.mu.Unlock()
	if got := defaultW.nextPollInterval(now.Add(time.Minute)); got != DefaultLocalIdlePollInterval {
		t.Fatalf("done swarm poll interval = %v, want %v", got, DefaultLocalIdlePollInterval)
	}

	customW := NewWatcher(WatcherConfig{
		Resolve:      ResolveOptions{ProviderSessionID: "missing", AppDataDir: t.TempDir()},
		PollInterval: 25 * time.Millisecond,
	})
	if got := customW.nextPollInterval(now.Add(time.Minute)); got != 25*time.Millisecond {
		t.Fatalf("custom PollInterval must stay fast at 25ms, got %v", got)
	}
}

func TestReadWorkerTranscriptPreservesCallIDAndToolCallPairAtLimitBoundary(t *testing.T) {
	appDataRoot := t.TempDir()
	convID := "conv-limit-pair"
	logsDir := filepath.Join(appDataRoot, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	lines := []string{
		`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"content=Brief"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE",` +
			`"tool_calls":[{"name":"read_file","args":{"Path":"a.go"}},` +
			`{"name":"run_command","args":{"CommandLine":"go test"}}]}`,
		`{"step_index":2,"source":"MODEL","type":"GENERIC","status":"DONE","content":"file a contents"}`,
		`{"step_index":3,"source":"MODEL","type":"GENERIC","status":"DONE","exit_code":0,"content":"ok"}`,
		`{"step_index":4,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","content":"All done"}`,
	}
	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	page, err := ReadWorkerTranscript(appDataRoot, convID, -1, 2)
	if err != nil {
		t.Fatalf("ReadWorkerTranscript: %v", err)
	}
	if !page.HasMore {
		t.Fatalf("expected HasMore=true when slicing tail")
	}
	if len(page.Items) < 5 {
		t.Fatalf("expected limit cut on tool_result to back up and keep paired tool_calls, got %+v", page.Items)
	}
	if page.Items[0].Kind != "tool_call" || page.Items[0].ToolName != "read_file" || page.Items[0].CallID != "1:0" {
		t.Fatalf("expected backed-up first item to be paired tool_call with CallID=1:0, got %+v", page.Items[0])
	}
	if page.Items[1].Kind != "tool_call" || page.Items[1].ToolName != "run_command" || page.Items[1].CallID != "1:1" {
		t.Fatalf("expected second item to be paired tool_call with CallID=1:1, got %+v", page.Items[1])
	}
	if page.Items[2].Kind != "tool_result" || page.Items[3].Kind != "tool_result" || page.Items[4].Kind != "message" {
		t.Fatalf("unexpected tail items: %+v", page.Items)
	}
}

func TestParseMentionsByteScannerEdgeCases(t *testing.T) {
	known := map[string]bool{"alpha": true, "beta_1": true, "worker-2": true}
	text := "@Alpha ping @beta_1 and @ALL; ignore foo@alpha path/to/@alpha @alpha again @unknown (@worker-2)"
	got, hasAll := ParseMentions(text, known)
	if !hasAll {
		t.Fatal("expected hasAll=true for @ALL")
	}
	want := []string{"alpha", "beta_1", "worker-2"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Fatalf("ParseMentions = %v, want %v", got, want)
	}
}

func TestReadWorkerTranscriptPrefixCheckpointAndRewriteInvalidation(t *testing.T) {
	appDataRoot := t.TempDir()
	convID := "conv-cp-cache"
	logsDir := filepath.Join(appDataRoot, "brain", convID, ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatalf("mkdir logs: %v", err)
	}
	var sb strings.Builder
	for i := 0; i <= 600; i++ {
		if i == 0 {
			sb.WriteString(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"content=Start"}` + "\n")
			continue
		}
		sb.WriteString(`{"step_index":` + strconv.Itoa(i) +
			`,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-test",` +
			`"input_tokens":10,"output_tokens":5,"content":"msg-` + strconv.Itoa(i) + `"}` + "\n")
	}
	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	if err := os.WriteFile(transcriptPath, []byte(sb.String()), 0o644); err != nil {
		t.Fatalf("write transcript: %v", err)
	}

	p1, err := ReadWorkerTranscript(appDataRoot, convID, 595, 50)
	if err != nil {
		t.Fatalf("ReadWorkerTranscript(1): %v", err)
	}
	p2, err := ReadWorkerTranscript(appDataRoot, convID, 595, 50)
	if err != nil {
		t.Fatalf("ReadWorkerTranscript(2): %v", err)
	}
	if p1.Model != "gemini-test" || p2.Model != p1.Model ||
		p1.Usage.InputTokens != 6000 || p2.Usage != p1.Usage ||
		len(p1.Items) != 5 || len(p2.Items) != 5 || p2.Items[4].Text != "msg-600" {
		t.Fatalf("checkpoint read mismatch:\np1=%+v\np2=%+v", p1, p2)
	}

	var sb2 strings.Builder
	for i := 0; i <= 600; i++ {
		if i == 0 {
			sb2.WriteString(`{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","status":"DONE","content":"content=Start"}` + "\n")
			continue
		}
		sb2.WriteString(`{"step_index":` + strconv.Itoa(i) +
			`,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","model":"gemini-v2",` +
			`"input_tokens":20,"output_tokens":5,"content":"rewritten-` + strconv.Itoa(i) + `"}` + "\n")
	}
	if err := os.WriteFile(transcriptPath, []byte(sb2.String()), 0o644); err != nil {
		t.Fatalf("rewrite transcript: %v", err)
	}
	p3, err := ReadWorkerTranscript(appDataRoot, convID, 595, 50)
	if err != nil {
		t.Fatalf("ReadWorkerTranscript(3): %v", err)
	}
	if p3.Usage.InputTokens != 12000 || p3.Model != "gemini-v2" || len(p3.Items) != 5 || p3.Items[4].Text != "rewritten-600" {
		t.Fatalf("rewrite must invalidate prefix checkpoint, got %+v", p3)
	}
}

func TestParseSessionExcludesBuiltInStallMonitorFromTasksAndStatus(t *testing.T) {
	root := t.TempDir()
	sid := "sess-stall-monitor"
	swarmDir := filepath.Join(root, "brain", sid, ".system_generated", "swarm")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(swarmDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeFile("swarm.json", `{"version":1,"swarm_id":"sw-mon","created_at":"2026-12-30T00:00:00Z"}`)
	writeFile("members.json", `{
		"title": "Monitor Filtering",
		"members": {
			"coordinator": {"conversation_id":"c0","role":"coordinator","phase":"RUNNING","wake_mode":"working","killed":false},
			"builder": {"conversation_id":"c1","role":"worker","phase":"KILLED","wake_mode":"mentions","killed":true},
			"monitor": {"conversation_id":"c2","role":"worker","phase":"RUNNING","wake_mode":"anything","killed":false}
		}
	}`)
	writeFile("plan.json", `{
		"goal": {"title": "Ship feature", "line": "Complete build."},
		"tasks": {"builder": "Build feature"},
		"threads": [{"id":"t1","title":"Build","tasks":["builder"]}]
	}`)
	writeFile("board.jsonl", strings.Join([]string{
		`{"seq":1,"agent":"coordinator","kind":"brief","text":"@builder Build feature","time":"2026-12-30T00:00:01Z"}`,
		`{"seq":2,"agent":"coordinator","kind":"brief",` +
			`"text":"@monitor You are this swarm's stall monitor. Load the swarm_monitor skill.","time":"2026-12-30T00:00:02Z"}`,
		`{"seq":3,"agent":"builder","text":"@coordinator [done] Built","time":"2026-12-30T00:01:00Z"}`,
	}, "\n")+"\n")

	snap, err := ReadSnapshot(root, sid, 1)
	if err != nil {
		t.Fatalf("ReadSnapshot: %v", err)
	}
	if snap.Status != StatusDone {
		t.Fatalf("Status = %q, want %q", snap.Status, StatusDone)
	}
	if snap.TasksDone != 1 || snap.TasksTotal != 1 || snap.OpenThreads != 0 {
		t.Fatalf("tasks = %d/%d open=%d, want 1/1 open=0", snap.TasksDone, snap.TasksTotal, snap.OpenThreads)
	}
	if snap.ActiveCount != 0 || snap.StandingByCount != 0 || snap.RetiredCount != 1 {
		t.Fatalf("counts = active:%d standing:%d retired:%d, want 0/0/1",
			snap.ActiveCount, snap.StandingByCount, snap.RetiredCount)
	}
	for _, th := range snap.Threads {
		if th.ID == "active-work" {
			t.Fatalf("unexpected Active Work thread from built-in monitor: %+v", th)
		}
	}
	var sawInternal bool
	for _, m := range snap.Members {
		if m.Name == "monitor" && m.Internal {
			sawInternal = true
		}
	}
	if !sawInternal {
		t.Fatalf("expected monitor member flagged Internal=true: %+v", snap.Members)
	}
	mg := BuildMentionsGraph(snap, GraphOptions{})
	for _, n := range mg.Nodes {
		if n.Name == "monitor" {
			t.Fatalf("silent internal monitor should be omitted from mentions graph: %+v", mg.Nodes)
		}
	}

	writeFile("plan.json", `{
		"goal": {"title": "Monitor feature", "line": "Custom worker named monitor."},
		"tasks": {"builder": "Build feature", "monitor": "Implement metrics monitor"},
		"threads": [{"id":"t1","title":"Build","tasks":["builder","monitor"]}]
	}`)
	plannedSnap, err := ReadSnapshot(root, sid, 2)
	if err != nil {
		t.Fatalf("ReadSnapshot(planned): %v", err)
	}
	if plannedSnap.TasksTotal != 2 || plannedSnap.Status != StatusIdle {
		t.Fatalf("explicitly planned monitor worker must not be treated as internal: tasks=%d/%d status=%q",
			plannedSnap.TasksDone, plannedSnap.TasksTotal, plannedSnap.Status)
	}

	writeFile("plan.json", `{
		"goal": {"title": "Optimize perf", "line": "Ship perf wins."},
		"tasks": {"builder": "Build feature", "monitor": "Watch swarm health and wake stalled agents"},
		"threads": [{"id":"t1","title":"Verify","tasks":["builder","monitor"]}]
	}`)
	writeFile("board.jsonl", strings.Join([]string{
		`{"seq":1,"agent":"coordinator","kind":"brief","text":"@builder Build feature","time":"2026-12-30T00:00:01Z"}`,
		`{"seq":2,"agent":"coordinator","kind":"brief",` +
			`"text":"@monitor You are this swarm's stall monitor. Load the swarm_monitor skill.","time":"2026-12-30T00:00:02Z"}`,
		`{"seq":3,"agent":"monitor","text":"@verifier-perf [stall] #1 is for you","time":"2026-12-30T00:00:30Z"}`,
		`{"seq":4,"agent":"verifier-perf","text":"@coordinator [done] all gates green","time":"2026-12-30T00:01:00Z"}`,
		`{"seq":5,"agent":"coordinator","text":"[done] swarm completed","time":"2026-12-30T00:01:05Z"}`,
	}, "\n")+"\n")
	plannedStallSnap, err := ReadSnapshot(root, sid, 3)
	if err != nil {
		t.Fatalf("ReadSnapshot(planned stall monitor): %v", err)
	}
	if plannedStallSnap.Status != StatusDone || plannedStallSnap.TasksDone != 1 || plannedStallSnap.TasksTotal != 1 ||
		plannedStallSnap.InReviewCount != 0 || plannedStallSnap.OpenThreads != 0 {
		t.Fatalf("planned stall monitor must stay internal and never show in-review/open: status=%q tasks=%d/%d inReview=%d open=%d",
			plannedStallSnap.Status, plannedStallSnap.TasksDone, plannedStallSnap.TasksTotal,
			plannedStallSnap.InReviewCount, plannedStallSnap.OpenThreads)
	}

	if detectMemberInReview(GroupStandingBy, Post{
		Seq: 3, Agent: "w1", Recipients: []string{"verifier-perf"},
		Text: "@verifier-perf [stall] ping",
	}, 0, nil) {
		t.Fatal("[stall] post mentioning verifier must never set InReview=true")
	}
	if detectMemberInReview(GroupStandingBy, Post{
		Seq: 3, Agent: "w1", Recipients: []string{"verifier-perf"},
		Text: "@verifier-perf [ready] please check",
	}, 0, map[string]int{"verifier-perf": 4}) {
		t.Fatal("review already completed by verifier after lastPost.Seq must clear InReview")
	}
	if detectMemberInReview(GroupStandingBy, Post{
		Seq: 3, Agent: "w1", Recipients: []string{"verifier-perf"},
		Text: "@verifier-perf [ready] please check",
	}, 5, nil) {
		t.Fatal("coordinator [done] after lastPost.Seq must clear InReview")
	}
}
