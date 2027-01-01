package bots

import (
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/desktop/chat/openui"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/theme"
	"github.com/Rycen7822/NeoWarp/platform/config"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func testBotsTokens() kit.Tokens {
	pal := theme.DefaultDeriver().Derive(theme.CampbellInput())
	return kit.ResolveTokens(kit.Tokens{
		Palette: pal,
		Ruler:   theme.DefaultLayoutRuler(),
	})
}

func assertBotsReactiveClean(t *testing.T, tt *ui.Tester) {
	t.Helper()
	if got := tt.Untracked(); len(got) > 0 {
		t.Errorf("untracked signal reads: %v", got)
	}
	if got := tt.OwnedWrites(); len(got) > 0 {
		t.Errorf("owned writes during render/effect: %v", got)
	}
	if got := tt.StoreWrites(); len(got) > 0 {
		t.Errorf("store writes during render/effect: %v", got)
	}
	if got := tt.StaticEffects(); len(got) > 0 {
		t.Errorf("static effects detected: %v", got)
	}
}

func TestNeedsYouFoldApprovalsNeverFolded(t *testing.T) {
	var rows []NeedRow
	for i := 1; i <= 4; i++ {
		rows = append(rows, NeedRow{Key: fmt.Sprintf("item-%d", i), Kind: NeedItem, Title: fmt.Sprintf("Item %d", i)})
	}
	for i := 1; i <= 6; i++ {
		rows = append(rows, NeedRow{Key: fmt.Sprintf("appr-%d", i), Kind: NeedApproval, Approval: true, Title: fmt.Sprintf("Appr %d", i)})
	}

	fold := ComputeNeedsYouFold(rows, false, "", false)
	if len(fold.Visible) != 6 {
		t.Fatalf("expected all 6 approvals visible even above cap 5, got %d", len(fold.Visible))
	}
	for i := range 6 {
		if !fold.Visible[i].Approval {
			t.Fatalf("row %d must be an approval sorted first", i)
		}
	}
	if fold.Hidden != 4 || !fold.Folds {
		t.Fatalf("expected 4 hidden non-approvals with Folds=true, got hidden=%d folds=%v", fold.Hidden, fold.Folds)
	}

	focused := ComputeNeedsYouFold(rows, false, "item-3", false)
	if len(focused.Visible) != 7 || focused.Visible[6].Key != "item-3" {
		t.Fatalf("expected focused hidden row preserved in visible list, got %+v", focused.Visible)
	}

	expanded := ComputeNeedsYouFold(rows, true, "", false)
	if len(expanded.Visible) != 10 || expanded.Hidden != 0 {
		t.Fatalf("expected all 10 visible when expanded, got %d hidden=%d", len(expanded.Visible), expanded.Hidden)
	}
}

func TestModuleMountUnmountCompareAndSwapAndTeardown(t *testing.T) {
	mod := NewModule(nil)
	if mod.IsMounted() {
		t.Fatal("fresh module must start unmounted")
	}

	var ctxA, ctxB ui.Context
	unbindA := mod.BindContext(&ctxA)
	if !mod.IsMounted() {
		t.Fatal("expected mounted after BindContext")
	}
	unbindB := mod.BindContext(&ctxB)
	unbindA()
	if !mod.IsMounted() {
		t.Fatal("stale unbindA must not clear newer mount binding B")
	}

	tornDown := 0
	mod.RegisterTeardown(func() { tornDown++ })
	mod.State.SettingsOpen.Set(true)
	mod.State.WizardOpen.Set(true)
	mod.Suspend()
	if mod.IsMounted() {
		t.Fatal("expected unmounted after Suspend")
	}
	if tornDown != 1 {
		t.Fatalf("expected teardown callback invoked once, got %d", tornDown)
	}
	if mod.State.SettingsOpen.Peek() || mod.State.WizardOpen.Peek() {
		t.Fatal("expected overlays closed on Suspend")
	}
	unbindB()
}

func TestSidebarBotsTreeAndWorkerCallbacks(t *testing.T) {
	var selectedBot, openedBotHome, openedChat, openedGroup, openedTerm, openedDiff string
	mod := NewModule(&CallbackActions{
		OnSelectBot:          func(botID string) { selectedBot = botID },
		OnOpenBotHome:        func(botID string) { openedBotHome = botID },
		OnOpenChat:           func(botID, chatID string) { openedChat = botID + ":" + chatID },
		OnOpenGroup:          func(botID, groupID string) { openedGroup = botID + ":" + groupID },
		OnOpenWorkerTerminal: func(botID, workerID string) { openedTerm = botID + ":" + workerID },
		OnOpenWorkerDiff:     func(botID, workerID string) { openedDiff = botID + ":" + workerID },
	})
	now := time.Now()
	mod.State.NowTick.Set(now)
	mod.State.Bots.Set([]BotSummary{
		{
			ID:                "bot-1",
			Name:              "Reviewer",
			NeedsYouCount:     2,
			RunningCount:      1,
			UsageLimitStopped: true,
			Chats: []BotChatNode{
				{
					ID:    "c1",
					Title: "Main Chat",
					Workers: []BotWorkerNode{
						{ID: "w1", Title: "Fix Lint", State: WorkerRunning, StartedAt: now.Add(-15 * time.Second), HasDiff: true},
						{ID: "w2", Title: "Wait Ask", State: WorkerNeedsYou},
						{ID: "w3", Title: "Sub Task", State: WorkerAskingBot},
						{ID: "w4", Title: "Lost Host", State: WorkerUnreachable},
						{ID: "w5", Title: "Unit Tests", State: WorkerDone, StartedAt: now.Add(-40 * time.Second), SettledAt: now},
						{ID: "w6", Title: "Build Job", State: WorkerFailed},
					},
				},
			},
			Groups: []BotGroupNode{
				{ID: "g1", Name: "Release Room", MemberNames: []string{"Reviewer", "Maintainer"}},
			},
		},
	})

	tt := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: testBotsTokens(), Module: mod})
	}, 360, 720)
	defer tt.Close()
	tt.Frame()

	wantTexts := []string{
		"Reviewer", "2", "Main chat", "Release Room", "Fix Lint", "15s",
		"Needs you", "Asking bot", "Unreachable", "40s", "Failed",
	}
	for _, expected := range wantTexts {
		if !tt.HasText(expected) {
			t.Fatalf("expected sidebar text %q, texts=%v", expected, tt.Texts())
		}
	}

	if err := tt.Click("Open bot Reviewer"); err != nil {
		t.Fatalf("click bot: %v", err)
	}
	if err := tt.RightClick("Open bot Reviewer"); err != nil {
		t.Fatalf("right-click bot: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open Bot Home"); err != nil {
		t.Fatalf("click open bot home from menu: %v", err)
	}
	if err := tt.Click("Chat Main Chat"); err != nil {
		t.Fatalf("click chat: %v", err)
	}
	if err := tt.Click("Group Release Room"); err != nil {
		t.Fatalf("click group: %v", err)
	}
	if err := tt.Click("Open worker Fix Lint"); err != nil {
		t.Fatalf("click worker terminal: %v", err)
	}
	if err := tt.Click("Diff Fix Lint"); err != nil {
		t.Fatalf("click worker diff: %v", err)
	}
	if selectedBot != "bot-1" || openedBotHome != "bot-1" || openedChat != "bot-1:c1" || openedGroup != "bot-1:g1" ||
		openedTerm != "bot-1:w1" || openedDiff != "bot-1:w1" {
		t.Fatalf("callbacks mismatch: sel=%q home=%q chat=%q grp=%q term=%q diff=%q",
			selectedBot, openedBotHome, openedChat, openedGroup, openedTerm, openedDiff)
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotHomePanelNeedsYouSkillProposalsAndItemDetail(t *testing.T) {
	var approvedAppr, approvedSkill, repliedAns, snoozedDur, startedSug, lookedBot, ranAuto, openedChip string
	mod := NewModule(&CallbackActions{
		OnApproveNeed:          func(_, id string) { approvedAppr = id },
		OnApproveSkillProposal: func(_, id string) { approvedSkill = id },
		OnReplyWorkItem:        func(_, _, ans string) { repliedAns = ans },
		OnSnoozeWorkItem:       func(_, _, dur string) { snoozedDur = dur },
		OnStartUpNext:          func(_, id string) { startedSug = id },
		OnTriggerLookNow:       func(botID string) { lookedBot = botID },
		OnRunAutomationNow:     func(_, id string) { ranAuto = id },
		OnOpenLinkChip:         func(_ string, ch ItemLinkChip) { openedChip = ch.Target },
	})
	mod.State.SelectedBotID.Set("bot-1")
	mod.State.Bots.Set([]BotSummary{{ID: "bot-1", Name: "Maintainer"}})
	mod.State.NeedsYou.Set([]NeedRow{
		{
			Key:         "appr-1",
			BotID:       "bot-1",
			Kind:        NeedApproval,
			Approval:    true,
			ApprovalID:  "req-99",
			Title:       "Run git push",
			CommandChip: "git push origin feature",
		},
		{
			Key:              "skill-1",
			BotID:            "bot-1",
			Kind:             NeedSkillProposal,
			ProposalID:       "prop-7",
			Title:            "Draft skill: go-vet-3os",
			ProposalEvidence: "Repeated 3-OS vet sequence in 4 chats",
			ProposalDiff:     "+name: go-vet-3os\n+Run windows/darwin/linux vet",
		},
	})
	mod.State.WorkItems.Set([]WorkItemView{
		{
			ID:     "it-1",
			BotID:  "bot-1",
			Number: 12,
			Title:  "Fix Windows pipe close",
			Status: "in-progress",
			Note:   "Waiting for choice",
			Links:  []ItemLinkChip{{Kind: "PR", Label: "#412", Target: "pr:412"}},
			Asks: []WorkItemAsk{
				{
					ID:       "a1",
					Question: "Which timeout?",
					Options:  []QuickOption{{Label: "10s", Recommended: true}, {Label: "30s"}},
				},
			},
		},
	})
	mod.State.UpNext.Set([]UpNextSuggestion{
		{ID: "sug-1", BotID: "bot-1", Title: "Audit stale branches", Summary: "3 merged branches remain"},
	})
	mod.State.Upcoming.Set([]UpcomingAutomation{
		{ID: "auto-1", BotID: "bot-1", Name: "PR Watch", Schedule: "Every 15m"},
	})

	tt := ui.NewTester(func() {
		HomePanelView(HomePanelProps{Tokens: testBotsTokens(), Module: mod})
	}, 600, 1200)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Allow appr-1"); err != nil {
		t.Fatalf("click approval: %v", err)
	}
	if err := tt.Click("Toggle proposal diff prop-7"); err != nil {
		t.Fatalf("toggle proposal diff: %v", err)
	}
	tt.Frame()
	if !tt.HasText("+name: go-vet-3os") {
		t.Fatalf("expected proposal diff shown, texts=%v", tt.Texts())
	}
	if err := tt.Click("Approve skill prop-7"); err != nil {
		t.Fatalf("approve skill: %v", err)
	}
	if err := tt.Click("Start suggestion sug-1"); err != nil {
		t.Fatalf("start up-next: %v", err)
	}
	if err := tt.Click("Trigger look around"); err != nil {
		t.Fatalf("look now: %v", err)
	}
	if err := tt.Click("Run automation auto-1"); err != nil {
		t.Fatalf("run automation: %v", err)
	}

	if err := tt.Click("Item Fix Windows pipe close"); err != nil {
		t.Fatalf("open item detail: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Open link #412"); err != nil {
		t.Fatalf("click PR chip: %v", err)
	}
	if err := tt.Click("Reply 10s"); err != nil {
		t.Fatalf("click quick reply: %v", err)
	}
	if err := tt.Click("Snooze 1d"); err != nil {
		t.Fatalf("click snooze: %v", err)
	}

	if approvedAppr != "req-99" || approvedSkill != "prop-7" || startedSug != "sug-1" ||
		lookedBot != "bot-1" || ranAuto != "auto-1" || openedChip != "pr:412" ||
		repliedAns != "10s" || snoozedDur != "1d" {
		t.Fatalf("unexpected callbacks: appr=%q skill=%q sug=%q look=%q auto=%q chip=%q reply=%q snooze=%q",
			approvedAppr, approvedSkill, startedSug, lookedBot, ranAuto, openedChip, repliedAns, snoozedDur)
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotSettingsDrillInAndAllowWorkerApprovals(t *testing.T) {
	var saved BotSettingsData
	var undoneID, oauthTool, deletedBot string
	var deletedFiles bool
	mod := NewModule(&CallbackActions{
		OnSaveBotSettings: func(d BotSettingsData) { saved = d },
		OnUndoMemoryEntry: func(_, id string) { undoneID = id },
		OnConnectToolOAuth: func(_, id string) {
			oauthTool = id
		},
		OnDeleteBotWithOptions: func(botID string, removeFiles bool) {
			deletedBot = botID
			deletedFiles = removeFiles
		},
	})
	mod.State.SettingsOpen.Set(true)
	mod.State.Settings.Set(BotSettingsData{
		BotID:                "bot-1",
		Name:                 "Reviewer",
		Agent:                "codex",
		Model:                "gpt-5",
		PermissionMode:       "ask",
		AllowWorkerApprovals: false,
		SoulText:             "Be concise.",
		MemoryText:           "- Prefers Go tests",
		MemoryTopicsCount:    2,
		MemoryHistory: []MemoryHistoryEntry{
			{ID: "mh-1", Version: 3, AuthorKind: "tidy-up", Summary: "Archived old notes", CanUndo: true},
		},
		Tools: []BotToolEntry{
			{ID: "t-gh", Name: "GitHub MCP", URL: "https://mcp.example.com", AuthKind: "oauth"},
		},
		OwnSkills:    []BotSkillEntry{{Name: "pr-review", Description: "PR checklist"}},
		LinkedSkills: []BotSkillEntry{{Name: "repo-style", Linked: true}},
	})

	toks := testBotsTokens()
	tt := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: toks, Module: mod})
		ModalsOverlay(toks, mod)
	}, 600, 960)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Settings Permissions & Worker Approvals"); err != nil {
		t.Fatalf("open permissions page: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Allow bot to approve own workers (L1/L2 allow-once only)"); err != nil {
		t.Fatalf("toggle allow_worker_approvals: %v", err)
	}
	tt.Frame()
	if !saved.AllowWorkerApprovals {
		t.Fatal("expected AllowWorkerApprovals saved true after toggle")
	}
	if err := tt.Click("Back from bot settings"); err != nil {
		t.Fatalf("back from permissions: %v", err)
	}
	tt.Frame()

	if err := tt.Click("Settings CLI Home Overrides"); err != nil {
		t.Fatalf("open cli homes: %v", err)
	}
	tt.Frame()
	if err := tt.Focus("Codex home override"); err != nil {
		t.Fatalf("focus codex home: %v", err)
	}
	tt.Type("D:\\codex-custom")
	if err := tt.Click("Save CLI home overrides"); err != nil {
		t.Fatalf("save cli homes: %v", err)
	}
	tt.Frame()
	if saved.CodexHome != "D:\\codex-custom" {
		t.Fatalf("expected CodexHome saved, got %q", saved.CodexHome)
	}

	if err := tt.Click("Back from bot settings"); err != nil {
		t.Fatalf("back to settings root: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Settings Memory & History"); err != nil {
		t.Fatalf("open memory page: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Undo memory mh-1"); err != nil {
		t.Fatalf("click memory undo: %v", err)
	}
	if err := tt.Click("Back from bot settings"); err != nil {
		t.Fatalf("back from memory: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Settings Tools (MCP & OAuth)"); err != nil {
		t.Fatalf("open tools page: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Connect OAuth t-gh"); err != nil {
		t.Fatalf("click oauth connect: %v", err)
	}
	if err := tt.Click("Back from bot settings"); err != nil {
		t.Fatalf("back from tools: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Delete bot"); err != nil {
		t.Fatalf("click delete bot: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm delete bot"); err != nil {
		t.Fatalf("confirm delete bot: %v", err)
	}

	if undoneID != "mh-1" || oauthTool != "t-gh" || deletedBot != "bot-1" || deletedFiles {
		t.Fatalf("settings callbacks mismatch: undo=%q oauth=%q delete=%q removeFiles=%v", undoneID, oauthTool, deletedBot, deletedFiles)
	}
	assertBotsReactiveClean(t, tt)
}

func TestCreationWizardTemplatesKickoffAndChiefOfStaff(t *testing.T) {
	var created CreateBotRequest
	var retriedBot, openedDigest string
	var mod *Module
	mod = NewModule(&CallbackActions{
		OnCreateBot: func(req CreateBotRequest) {
			created = req
			mod.State.Kickoff.Set(KickoffState{
				Active:       true,
				BotID:        "bot-new",
				BotName:      req.Name,
				CreateStatus: KickoffDone,
				StartStatus:  KickoffFailed,
				FirstMsg:     KickoffPending,
				ErrorText:    "CLI probe timed out",
			})
		},
		OnRetryKickoff:    func(botID string) { retriedBot = botID },
		OnOpenDigestEntry: func(e DigestEntry) { openedDigest = e.ID },
	})

	tt := ui.NewTester(func() {
		CreationWizardView(WizardProps{Tokens: testBotsTokens(), Module: mod})
	}, 640, 820)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Wizard mode template"); err != nil {
		t.Fatalf("switch to template mode: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Submit new bot"); err != nil {
		t.Fatalf("submit new bot directly after template mode switch: %v", err)
	}
	tt.Frame()
	if created.Name != "Code Reviewer" || len(created.SelectedSkills) != 2 {
		t.Fatalf("unexpected CreateBotRequest: %+v", created)
	}
	if !tt.HasText("CLI probe timed out") {
		t.Fatalf("expected kickoff error shown, texts=%v", tt.Texts())
	}
	if err := tt.Click("Retry bot kickoff"); err != nil {
		t.Fatalf("click retry kickoff: %v", err)
	}
	if retriedBot != "bot-new" {
		t.Fatalf("expected retried bot-new, got %q", retriedBot)
	}
	assertBotsReactiveClean(t, tt)

	mod.State.ChiefOfStaff.Set(ChiefOfStaffDigest{
		Now:          []DigestEntry{{ID: "d1", BotID: "bot-1", BotName: "Reviewer", Title: "Review PR #99"}},
		Today:        []DigestEntry{{ID: "d2", BotID: "bot-2", BotName: "Maintainer", Title: "Cut tag"}},
		BeingHandled: []DigestEntry{{ID: "d3", BotID: "bot-1", BotName: "Reviewer", Title: "CI watch"}},
		Done:         []DigestEntry{{ID: "d4", BotID: "bot-2", BotName: "Maintainer", Title: "Tidy memory"}},
	})
	ttCos := ui.NewTester(func() {
		ChiefOfStaffView(ChiefOfStaffProps{Tokens: testBotsTokens(), Module: mod})
	}, 640, 820)
	defer ttCos.Close()
	ttCos.Frame()
	for _, want := range []string{"Now", "Today", "Being handled", "Done", "Review PR #99"} {
		if !ttCos.HasText(want) {
			t.Fatalf("expected Chief of Staff text %q, texts=%v", want, ttCos.Texts())
		}
	}
	if err := ttCos.Click("Digest entry Review PR #99"); err != nil {
		t.Fatalf("click digest entry: %v", err)
	}
	if openedDigest != "d1" {
		t.Fatalf("expected openedDigest d1, got %q", openedDigest)
	}
	assertBotsReactiveClean(t, ttCos)
}

func TestBotsZeroWebViewAndNoHardcodedColorsAST(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	fset := token.NewFileSet()
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		var codeLines []string
		for _, ln := range strings.Split(string(raw), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "//") {
				continue
			}
			codeLines = append(codeLines, ln)
		}
		codeOnly := strings.Join(codeLines, "\n")
		for _, forbidden := range []string{"webview", "WebView", "wails", "s.RGB(", "s.RGBA(", ".Hex("} {
			if strings.Contains(codeOnly, forbidden) {
				t.Errorf("%s contains forbidden token %q", name, forbidden)
			}
		}
		f, err := parser.ParseFile(fset, name, raw, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.Contains(strings.ToLower(path), "webview") {
				t.Errorf("%s imports forbidden package %q", name, path)
			}
		}
	}
}

func TestBotsMultiViewMountSuspendRaceAndSettingsPreserveEdits(t *testing.T) {
	mod := NewModule(nil)
	mod.State.SelectedBotID.Set("bot-1")
	mod.State.Bots.Set([]BotSummary{
		{ID: "bot-1", Name: "Reviewer"},
		{ID: "bot-2", Name: "Maintainer"},
	})
	mod.State.SettingsOpen.Set(true)
	mod.State.ActiveItemID.Set("item-9")

	ttSide := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: testBotsTokens(), Module: mod})
	}, 320, 640)
	ttSide.Frame()

	ttHome := ui.NewTester(func() {
		HomePanelView(HomePanelProps{Tokens: testBotsTokens(), Module: mod})
	}, 640, 720)
	defer ttHome.Close()
	ttHome.Frame()

	ttSide.Close()
	if !mod.IsMounted() {
		t.Fatal("unmounting SidebarView must not drop HomePanelView mount binding")
	}
	posted := false
	if !mod.Post(func() { posted = true }) {
		t.Fatal("expected Mod.Post to succeed while HomePanelView remains mounted")
	}
	ttHome.Frame()
	if !posted {
		t.Fatal("expected posted callback executed on HomePanelView frame")
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		mod.Suspend()
	}()
	for range 5 {
		ttHome.Frame()
		time.Sleep(2 * time.Millisecond)
	}
	wg.Wait()
	ttHome.Frame()
	if mod.IsMounted() {
		t.Fatal("expected unmounted after Suspend")
	}
	if mod.State.SettingsOpen.Peek() || mod.State.WizardOpen.Peek() || mod.State.ChiefOfStaffOpen.Peek() {
		t.Fatal("expected overlays closed on UI thread after Suspend")
	}
	assertBotsReactiveClean(t, ttHome)

	modSwitch := NewModule(nil)
	modSwitch.State.Bots.Set([]BotSummary{
		{ID: "bot-1", Name: "BotOne"},
		{ID: "bot-2", Name: "BotTwo"},
	})
	modSwitch.State.SelectedBotID.Set("bot-1")
	modSwitch.State.SettingsOpen.Set(true)
	modSwitch.State.ActiveItemID.Set("item-1")
	ttSwitch := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: testBotsTokens(), Module: modSwitch})
	}, 320, 640)
	defer ttSwitch.Close()
	ttSwitch.Frame()
	if err := ttSwitch.Click("Open bot BotTwo"); err != nil {
		t.Fatalf("click BotTwo: %v", err)
	}
	ttSwitch.Frame()
	if modSwitch.State.SettingsOpen.Peek() || modSwitch.State.ActiveItemID.Peek() != "" {
		t.Fatalf("expected SettingsOpen=false and ActiveItemID='' after switching bots, got open=%v item=%q",
			modSwitch.State.SettingsOpen.Peek(), modSwitch.State.ActiveItemID.Peek())
	}
	assertBotsReactiveClean(t, ttSwitch)

	var savedSoul string
	modEdit := NewModule(&CallbackActions{
		OnSaveBotSettings: func(d BotSettingsData) { savedSoul = d.SoulText },
	})
	modEdit.State.SettingsOpen.Set(true)
	modEdit.State.SettingsPage.Set("soul")
	modEdit.State.Settings.Set(BotSettingsData{
		BotID:    "bot-1",
		Name:     "Reviewer",
		SoulText: "Initial soul",
	})
	ttEdit := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: testBotsTokens(), Module: modEdit})
	}, 600, 800)
	defer ttEdit.Close()
	ttEdit.Frame()

	if err := ttEdit.Focus("Soul editor"); err != nil {
		t.Fatalf("focus soul editor: %v", err)
	}
	ttEdit.Type("unsaved ")
	ttEdit.Frame()

	modEdit.State.Settings.Set(BotSettingsData{
		BotID:             "bot-1",
		Name:              "Reviewer",
		SoulText:          "Initial soul",
		MemoryTopicsCount: 7,
	})
	ttEdit.Frame()
	if err := ttEdit.Click("Save soul text"); err != nil {
		t.Fatalf("save soul after refresh: %v", err)
	}
	ttEdit.Frame()
	if !strings.Contains(savedSoul, "unsaved ") || !strings.Contains(savedSoul, "Initial soul") {
		t.Fatalf("expected unsaved soul edit preserved across Settings refresh, got %q", savedSoul)
	}
	modEdit.State.Settings.Set(BotSettingsData{
		BotID:    "bot-2",
		Name:     "Maintainer",
		SoulText: "Bot 2 soul",
	})
	ttEdit.Frame()
	if err := ttEdit.Focus("Soul editor"); err != nil {
		t.Fatalf("focus soul editor for bot-2: %v", err)
	}
	ttEdit.Type("!")
	ttEdit.Frame()
	if err := ttEdit.Click("Save soul text"); err != nil {
		t.Fatalf("save soul for bot-2: %v", err)
	}
	ttEdit.Frame()
	if !strings.Contains(savedSoul, "Bot 2 soul") || strings.Contains(savedSoul, "Initial soul") {
		t.Fatalf("expected soul editor to sync when switching to bot-2, got %q", savedSoul)
	}
	assertBotsReactiveClean(t, ttEdit)
}

func TestHomePanelEmptySelectionHidesDeletedBotItems(t *testing.T) {
	mod := NewModule(nil)
	mod.State.SelectedBotID.Set("")
	mod.State.ActiveItemID.Set("ghost-item-1")
	mod.State.NeedsYou.Set([]NeedRow{
		{Key: "ghost-need", BotID: "bot-deleted", Kind: NeedItem, Title: "Deleted Bot Need", ItemID: "ghost-item-1"},
	})
	mod.State.WorkItems.Set([]WorkItemView{
		{ID: "ghost-item-1", BotID: "bot-deleted", Number: 7, Title: "Deleted Bot Work Item", Status: "in-progress"},
	})
	mod.State.UpNext.Set([]UpNextSuggestion{
		{ID: "ghost-sug", BotID: "bot-deleted", Title: "Deleted Bot Suggestion"},
	})
	mod.State.Upcoming.Set([]UpcomingAutomation{
		{ID: "ghost-auto", BotID: "bot-deleted", Name: "Deleted Bot Cron"},
	})

	if got := filterForBot(mod.State.WorkItems.Peek(), "   ", func(it WorkItemView) string { return it.BotID }); got != nil {
		t.Fatalf("expected nil for whitespace botID, got %+v", got)
	}

	tt := ui.NewTester(func() {
		HomePanelView(HomePanelProps{Tokens: testBotsTokens(), Module: mod})
	}, 600, 900)
	defer tt.Close()
	tt.Frame()

	for _, leaked := range []string{
		"Deleted Bot Need",
		"Deleted Bot Work Item",
		"Deleted Bot Suggestion",
		"Deleted Bot Cron",
	} {
		if tt.HasText(leaked) {
			t.Fatalf("empty selection leaked deleted-bot text %q, texts=%v", leaked, tt.Texts())
		}
	}
	if !tt.HasText("Select a bot from the sidebar or create a new bot to get started.") {
		t.Fatalf("expected empty Bot Home guard state, texts=%v", tt.Texts())
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotSettingsRollsBackOptimisticStateOnRPCFailure(t *testing.T) {
	failToggle := true
	var mod *Module
	mod = NewModule(&CallbackActions{
		OnToggleBotPaused: func(_ string, _ bool) {
			if failToggle {
				mod.State.Notice.Set("Pause toggle failed: simulated RPC error")
			}
		},
		OnSaveBotSettings: func(_ BotSettingsData) {},
	})
	mod.State.SettingsOpen.Set(true)
	mod.State.Settings.Set(BotSettingsData{
		BotID:                "bot-1",
		Name:                 "Reviewer",
		Agent:                "codex",
		Model:                "gpt-5",
		PermissionMode:       "ask",
		AllowWorkerApprovals: false,
		Paused:               false,
	})

	tt := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: testBotsTokens(), Module: mod})
	}, 600, 960)
	defer tt.Close()
	tt.Frame()

	for attempt := range 2 {
		if err := tt.Click("Toggle pause bot"); err != nil {
			t.Fatalf("attempt %d click Toggle pause bot: %v", attempt, err)
		}
		tt.Frame()
		if mod.State.Settings.Peek().Paused {
			t.Fatalf("attempt %d: expected Paused rolled back to false on RPC failure", attempt)
		}
		if !tt.HasText("Pause bot") {
			t.Fatalf("attempt %d: expected Pause bot label after rollback, texts=%v", attempt, tt.Texts())
		}
	}

	failToggle = false
	if err := tt.Click("Toggle pause bot"); err != nil {
		t.Fatalf("click Toggle pause bot on success: %v", err)
	}
	tt.Frame()
	if !mod.State.Settings.Peek().Paused || !tt.HasText("Resume bot") {
		t.Fatalf("expected Paused=true after successful toggle, paused=%v texts=%v",
			mod.State.Settings.Peek().Paused, tt.Texts())
	}

	if err := tt.Click("Settings Permissions & Worker Approvals"); err != nil {
		t.Fatalf("open permissions page: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Allow bot to approve own workers (L1/L2 allow-once only)"); err != nil {
		t.Fatalf("toggle allow_worker_approvals: %v", err)
	}
	tt.Frame()
	if !mod.State.Settings.Peek().AllowWorkerApprovals {
		t.Fatal("expected optimistic AllowWorkerApprovals=true before async failure")
	}

	if !mod.Post(func() { mod.State.Notice.Set("Save failed: rpc error") }) {
		t.Fatal("expected SettingsView mounted context for async notice")
	}
	tt.Frame()
	if mod.State.Settings.Peek().AllowWorkerApprovals {
		t.Fatal("expected AllowWorkerApprovals rolled back to false after async Save failed notice")
	}

	if err := tt.Click("Allow bot to approve own workers (L1/L2 allow-once only)"); err != nil {
		t.Fatalf("re-toggle allow_worker_approvals: %v", err)
	}
	tt.Frame()
	confirmed := mod.State.Settings.Peek()
	if !mod.Post(func() { mod.State.Settings.Set(confirmed) }) {
		t.Fatal("expected mounted context for authoritative refresh")
	}
	tt.Frame()
	if !mod.Post(func() { mod.State.Notice.Set("Save failed: stale unrelated error") }) {
		t.Fatal("expected mounted context for unrelated notice")
	}
	tt.Frame()
	if !mod.State.Settings.Peek().AllowWorkerApprovals {
		t.Fatal("late failure notice must not roll back already-refreshed settings")
	}

	assertBotsReactiveClean(t, tt)
}

func TestWizardAutoFocusEscapeAndSettingsRootBackToHome(t *testing.T) {
	lightToks := kit.ResolveTokens(kit.Tokens{
		Palette: theme.DefaultDeriver().Derive(theme.LightInput()),
		Ruler:   theme.DefaultLayoutRuler(),
	})

	mod := NewModule(nil)
	mod.State.WizardOpen.Set(true)
	ttWiz := ui.NewTester(func() {
		CreationWizardView(WizardProps{Tokens: lightToks, Module: mod})
	}, 640, 820)
	defer ttWiz.Close()
	ttWiz.Frame()

	if !ttWiz.Focused("Wizard bot name") {
		t.Fatal("expected Wizard bot name auto-focused on open")
	}
	ttWiz.Type("ReviewBot")
	ttWiz.Key(0, ui.KeyEscape)
	ttWiz.Frame()
	if mod.State.WizardOpen.Peek() {
		t.Fatal("expected Escape to close wizard")
	}
	assertBotsReactiveClean(t, ttWiz)

	modHome := NewModule(nil)
	modHome.State.SelectedBotID.Set("bot-1")
	modHome.State.Bots.Set([]BotSummary{{ID: "bot-1", Name: "Scout"}})
	modHome.State.Settings.Set(BotSettingsData{BotID: "bot-1", Name: "Scout", Agent: "codex", PermissionMode: "ask"})
	modHome.State.SettingsOpen.Set(true)
	closedPanel := false
	ttHome := ui.NewTester(func() {
		HomePanelView(HomePanelProps{
			Tokens:  lightToks,
			Module:  modHome,
			OnClose: func() { closedPanel = true },
		})
	}, 420, 900)
	defer ttHome.Close()
	ttHome.Frame()

	if err := ttHome.Click("Back to bot home"); err != nil {
		t.Fatalf("click Back to bot home on Settings root: %v", err)
	}
	ttHome.Frame()
	if modHome.State.SettingsOpen.Peek() || closedPanel {
		t.Fatalf("expected SettingsOpen=false and panel still open, got open=%v closed=%v",
			modHome.State.SettingsOpen.Peek(), closedPanel)
	}
	assertBotsReactiveClean(t, ttHome)
}

func TestBotHomeWorkItemOpenUIRenderingAndActions(t *testing.T) {
	var repliedBot, repliedItem, repliedAns string
	var openedChip ItemLinkChip
	mod := NewModule(&CallbackActions{
		OnReplyWorkItem: func(botID, itemID, ans string) {
			repliedBot, repliedItem, repliedAns = botID, itemID, ans
		},
		OnOpenLinkChip: func(_ string, ch ItemLinkChip) {
			openedChip = ch
		},
	})
	mod.State.SelectedBotID.Set("bot-1")
	mod.State.Bots.Set([]BotSummary{{ID: "bot-1", Name: "ReleaseBot"}})
	note := strings.Join([]string{
		"Ready to ship v1.2.",
		"```openui",
		`$reason = "CI green"`,
		`root = Card("Release Check", [`,
		`  Input("reason", "Release note", $reason),`,
		`  Row([`,
		`    Button("Approve deploy", Action([@ToAssistant("Approve deploy")]), "primary"),`,
		`    Button("Review diff", Action([@OpenDiff("cmd/main.go")]), "secondary")`,
		`  ])`,
		`], "All tests passed")`,
		"```",
	}, "\n")
	mod.State.WorkItems.Set([]WorkItemView{{
		ID:     "it-42",
		BotID:  "bot-1",
		Number: 42,
		Title:  "Ship v1.2",
		Status: "needs-you",
		Note:   note,
	}})
	mod.State.ActiveItemID.Set("it-42")

	tt := ui.NewTester(func() {
		HomePanelView(HomePanelProps{Tokens: testBotsTokens(), Module: mod})
	}, 620, 960)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("Ready to ship v1.2.") || !tt.HasText("Release Check") {
		t.Fatalf("expected both prose and OpenUI card in WorkItem detail, texts=%v", tt.Texts())
	}
	if err := tt.Click("Approve deploy"); err != nil {
		t.Fatalf("click Approve deploy: %v", err)
	}
	tt.Frame()
	if repliedBot != "bot-1" || repliedItem != "it-42" || !strings.Contains(repliedAns, "Approve deploy") ||
		!strings.Contains(repliedAns, "reason: CI green") {
		t.Fatalf("unexpected OpenUI reply: bot=%q item=%q ans=%q", repliedBot, repliedItem, repliedAns)
	}
	if err := tt.Click("Review diff"); err != nil {
		t.Fatalf("click Review diff: %v", err)
	}
	tt.Frame()
	if openedChip.Kind != "diff" || openedChip.Target != "cmd/main.go" {
		t.Fatalf("unexpected OpenDiff chip: %+v", openedChip)
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotsSidebarChevronAndTreeCollapseAnimateCleanly(t *testing.T) {
	mod := NewModule(nil)
	mod.State.Bots.Set([]BotSummary{{
		ID:   "b-1",
		Name: "Scout",
		Chats: []BotChatNode{{
			ID:    "main",
			Title: "Main chat",
		}},
	}})
	tt := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: testBotsTokens(), Module: mod})
	}, 280, 500)
	defer tt.Close()
	tt.Frame()
	tt.Advance(240 * time.Millisecond)

	mod.State.CollapsedBots.Toggle("b-1")
	tt.Frame()
	if !tt.Animating() {
		t.Fatal("expected bots sidebar chevron + tree collapse to animate")
	}
	tt.Advance(260 * time.Millisecond)
	if tt.Animating() {
		t.Fatal("expected bots sidebar collapse animation to settle")
	}

	mod.State.CollapsedBots.Toggle("b-1")
	tt.Frame()
	tt.Advance(260 * time.Millisecond)
	mod.State.MarkPointerNav("chat:bot-b-1-main")
	activeChat := ui.NewSignal("bot-b-1-main")
	upperExpanded := ui.NewSignal(true)
	ttShift := ui.NewTester(func() {
		ui.Column().Style(s.Width(280), s.Height(500)).Children(func() {
			ui.Dynamic(func() {
				topH := float32(20)
				if upperExpanded.Get() {
					topH = 100
				}
				ui.Untrack(func() struct{} {
					ui.Box().Style(s.Width(s.Fill), s.Height(topH), s.NoShrink(true))
					ui.Box().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).Children(func() {
						SidebarView(SidebarProps{
							Tokens:        testBotsTokens(),
							Module:        mod,
							ActiveChatKey: activeChat.Get,
						})
					})
					return struct{}{}
				})
			})
		})
	}, 280, 500)
	defer ttShift.Close()
	ttShift.Frame()
	ttShift.Advance(260 * time.Millisecond)

	upperExpanded.Set(false)
	ttShift.Frame()
	if ttShift.Animating() {
		t.Fatal("shifting bots sidebar layout must not replay detached pointer-nav highlight glide")
	}
	assertBotsReactiveClean(t, ttShift)
	assertBotsReactiveClean(t, tt)
}

func TestBotsSidebarAndHomeZhCNKeepsBotsTerm(t *testing.T) {
	zhToks := testBotsTokens()
	zhToks.Locale = config.LocaleZhCN

	mod := NewModule(nil)
	mod.State.SelectedBotID.Set("b-1")
	mod.State.Bots.Set([]BotSummary{{
		ID:   "b-1",
		Name: "Scout",
		Chats: []BotChatNode{{
			ID:        "default",
			Title:     "Main chat",
			IsDefault: true,
		}},
	}})

	ttSide := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: zhToks, Module: mod})
	}, 280, 500)
	defer ttSide.Close()
	ttSide.Frame()

	if !ttSide.HasText("主对话") {
		t.Fatalf("expected zh-CN '主对话' in bots sidebar; texts=%v", ttSide.Texts())
	}
	for _, txt := range ttSide.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("bots sidebar must never translate Bots to '机器人'; got %q", txt)
		}
	}
	assertBotsReactiveClean(t, ttSide)

	ttHome := ui.NewTester(func() {
		HomePanelView(HomePanelProps{Tokens: zhToks, Module: mod})
	}, 600, 900)
	defer ttHome.Close()
	ttHome.Frame()

	if !ttHome.HasText("打开对话即可向该 Bot 布置任务。待你审批、工作项与定时运行记录都会汇集在此。") || !ttHome.HasText("下一步建议") {
		t.Fatalf("expected zh-CN calm empty Home copy; texts=%v", ttHome.Texts())
	}
	for _, txt := range ttHome.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("bots home must never translate Bots to '机器人'; got %q", txt)
		}
	}
	assertBotsReactiveClean(t, ttHome)
}

func TestBotsSidebarContextMenusAndMultiSession(t *testing.T) {
	zhToks := testBotsTokens()
	zhToks.Locale = config.LocaleZhCN

	var createdBot, openedChat, deletedChat, pausedBot string
	var pausedVal bool
	mod := NewModule(&CallbackActions{
		OnCreateChat:      func(botID string) { createdBot = botID },
		OnOpenChat:        func(botID, chatID string) { openedChat = botID + ":" + chatID },
		OnDeleteChat:      func(botID, chatID string) { deletedChat = botID + ":" + chatID },
		OnToggleBotPaused: func(botID string, paused bool) { pausedBot, pausedVal = botID, paused },
	})
	mod.State.CollapsedBots.Set("b-1", true)
	mod.State.Bots.Set([]BotSummary{{
		ID:   "b-1",
		Name: "Scout",
		Chats: []BotChatNode{
			{ID: "default", Title: "Main chat", IsDefault: true},
			{ID: "s-2", Title: "Session 2"},
		},
	}})

	tt := ui.NewTester(func() {
		SidebarView(SidebarProps{Tokens: zhToks, Module: mod})
		ModalsOverlay(zhToks, mod)
	}, 420, 560)
	defer tt.Close()
	tt.Frame()

	if err := tt.RightClick("Open bot Scout"); err != nil {
		t.Fatalf("right-click bot row: %v", err)
	}
	tt.Frame()
	for _, want := range []string{"新建会话", "打开 Bot 主页", "Bot 设置", "暂停 Bot", "删除 Bot"} {
		if !tt.HasText(want) {
			t.Fatalf("bot context menu missing %q; texts=%v", want, tt.Texts())
		}
	}
	for _, txt := range tt.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("bot context menu must not contain '机器人'; got %q", txt)
		}
	}
	if err := tt.Click("新建会话"); err != nil {
		t.Fatalf("click 新建会话: %v", err)
	}
	tt.Frame()
	if createdBot != "b-1" || mod.State.CollapsedBots.PeekHas("b-1") {
		t.Fatalf("expected CreateChat(b-1) and expanded bot tree, created=%q collapsed=%v",
			createdBot, mod.State.CollapsedBots.PeekHas("b-1"))
	}
	if !tt.HasText("会话 2") {
		t.Fatalf("expected localized '会话 2' in sidebar; texts=%v", tt.Texts())
	}

	if err := tt.RightClick("Open bot Scout"); err != nil {
		t.Fatalf("right-click bot row for pause: %v", err)
	}
	tt.Frame()
	if err := tt.Click("暂停 Bot"); err != nil {
		t.Fatalf("click 暂停 Bot: %v", err)
	}
	if pausedBot != "b-1" || !pausedVal {
		t.Fatalf("expected ToggleBotPaused(b-1, true), got (%q, %v)", pausedBot, pausedVal)
	}

	if err := tt.RightClick("Open bot Scout"); err != nil {
		t.Fatalf("right-click bot row for delete: %v", err)
	}
	tt.Frame()
	if err := tt.Click("删除 Bot"); err != nil {
		t.Fatalf("click 删除 Bot: %v", err)
	}
	delModal := mod.State.DeleteBotModal.Peek()
	if delModal == nil || delModal.BotID != "b-1" || delModal.BotName != "Scout" {
		t.Fatalf("expected Delete bot menu item to open centered DeleteBotModal for b-1, got %+v", delModal)
	}
	tt.Frame()
	if err := tt.Click("Cancel delete bot"); err != nil {
		t.Fatalf("cancel delete bot modal: %v", err)
	}
	tt.Frame()

	if err := tt.RightClick("Chat Main chat"); err != nil {
		t.Fatalf("right-click main chat row: %v", err)
	}
	tt.Frame()
	if !tt.HasText("打开会话") || !tt.HasText("重命名会话") || !tt.HasText("删除会话") {
		t.Fatalf("Main chat menu must show 打开会话, 重命名会话 and 删除会话; texts=%v", tt.Texts())
	}
	if err := tt.Click("删除会话"); err != nil {
		t.Fatalf("click 删除会话 on Main chat: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm delete session"); err != nil {
		t.Fatalf("confirm delete Main chat: %v", err)
	}
	if deletedChat != "b-1:default" {
		t.Fatalf("expected DeleteChat(b-1, default), got %q", deletedChat)
	}

	if err := tt.RightClick("Chat Main chat"); err != nil {
		t.Fatalf("right-click main chat row to open: %v", err)
	}
	tt.Frame()
	if err := tt.Click("打开会话"); err != nil {
		t.Fatalf("click 打开会话: %v", err)
	}
	if openedChat != "b-1:default" {
		t.Fatalf("expected OpenChat(b-1, default), got %q", openedChat)
	}

	if err := tt.RightClick("Chat Session 2"); err != nil {
		t.Fatalf("right-click side session row: %v", err)
	}
	tt.Frame()
	if !tt.HasText("删除会话") {
		t.Fatalf("side session menu missing 删除会话; texts=%v", tt.Texts())
	}
	if err := tt.Click("删除会话"); err != nil {
		t.Fatalf("click 删除会话: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm delete session"); err != nil {
		t.Fatalf("confirm delete session: %v", err)
	}
	if deletedChat != "b-1:s-2" {
		t.Fatalf("expected DeleteChat(b-1, s-2), got %q", deletedChat)
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotsModalsDeleteRenameScheduleAndTool(t *testing.T) {
	var deletedID string
	var deletedFiles bool
	var renamedBot, renamedName string
	var schedReq ScheduleUpsertRequest
	var toolReq UpsertToolRequest

	mod := NewModule(&CallbackActions{
		OnDeleteBotWithOptions: func(botID string, removeFiles bool) {
			deletedID = botID
			deletedFiles = removeFiles
		},
		OnRenameBot:      func(botID, name string) { renamedBot, renamedName = botID, name },
		OnUpsertSchedule: func(req ScheduleUpsertRequest) { schedReq = req },
		OnUpsertTool:     func(req UpsertToolRequest) { toolReq = req },
	})
	toks := testBotsTokens()
	tt := ui.NewTester(func() {
		ModalsOverlay(toks, mod)
	}, 640, 560)
	defer tt.Close()
	tt.Frame()

	mod.State.DeleteBotModal.Set(&DeleteBotModalState{BotID: "bot-exact", BotName: "AlphaBot"})
	tt.Frame()
	if !tt.HasText(`Delete bot "AlphaBot"?`) {
		t.Fatalf("expected exact bot name in delete modal, texts=%v", tt.Texts())
	}
	if err := tt.Click("Delete local bot folder files"); err != nil {
		t.Fatalf("toggle remove files: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Confirm delete bot"); err != nil {
		t.Fatalf("confirm delete: %v", err)
	}
	tt.Frame()
	if deletedID != "bot-exact" || !deletedFiles {
		t.Fatalf("delete modal mismatch: id=%q removeFiles=%v", deletedID, deletedFiles)
	}

	mod.State.RenameModal.Set(&RenameModalState{Kind: "bot", BotID: "bot-1", CurrentName: "Old"})
	tt.Frame()
	if err := tt.Focus("Rename value"); err != nil {
		t.Fatalf("focus rename input: %v", err)
	}
	tt.Type("New")
	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	if renamedBot != "bot-1" || !strings.Contains(renamedName, "New") {
		t.Fatalf("rename modal submit mismatch: bot=%q name=%q", renamedBot, renamedName)
	}

	mod.State.ScheduleModal.Set(&ScheduleModalState{BotID: "bot-1", Schedule: "0 9 * * 1-5", Enabled: true})
	tt.Frame()
	_ = tt.Focus("Schedule name")
	tt.Type("Morning Triage")
	_ = tt.Focus("Schedule prompt")
	tt.Type("Check open PRs")
	if err := tt.Click("Save schedule"); err != nil {
		t.Fatalf("save schedule: %v", err)
	}
	tt.Frame()
	if schedReq.BotID != "bot-1" || schedReq.Name != "Morning Triage" || schedReq.Prompt != "Check open PRs" {
		t.Fatalf("schedule modal mismatch: %+v", schedReq)
	}

	mod.State.ToolModal.Set(&ToolModalState{BotID: "bot-1"})
	tt.Frame()
	if err := tt.Focus("MCP tool name"); err != nil {
		t.Fatalf("focus tool name: %v", err)
	}
	tt.Type("linear")
	tt.Frame()
	if err := tt.Focus("MCP endpoint URL input"); err != nil {
		t.Fatalf("focus tool url: %v", err)
	}
	tt.Type("https://mcp.linear.app/sse")
	tt.Frame()
	if err := tt.Click("Auth OAuth"); err != nil {
		t.Fatalf("select oauth: %v", err)
	}
	tt.Frame()
	if err := tt.Click("Save MCP tool"); err != nil {
		t.Fatalf("save tool: %v", err)
	}
	tt.Frame()
	if toolReq.BotID != "bot-1" || toolReq.Name != "linear" || toolReq.AuthMode != "oauth" ||
		toolReq.URL != "https://mcp.linear.app/sse" {
		t.Fatalf("tool modal mismatch: %+v texts=%v", toolReq, tt.Texts())
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotHomeWidgetsStripRenderingEditsActionsDeleteAndZhLocale(t *testing.T) {
	var actionBot, actionWidgetID, actionType string
	var editBot, editWidgetID, editField string
	var editVal any
	var editRev int64
	var deletedBot, deletedWidgetID string

	mod := NewModule(nil)
	mod.State.SelectedBotID.Set("bot-1")
	mod.State.Bots.Set([]BotSummary{{ID: "bot-1", Name: "OpsBot"}})

	widgetSrc := strings.Join([]string{
		"$count = 1",
		`root = Column([`,
		`  Text("Count: " + $count),`,
		`  Row([`,
		`    Button("Increment", Action([@Set($count, $count + 1)]), "secondary"),`,
		`    Button("Sync now", Action([@ToAssistant("Sync ops")]), "primary")`,
		`  ])`,
		`])`,
	}, "\n")

	widgetsSig := ui.NewSignalFunc([]bothome.HomeWidgetRecord{
		{
			ID:           "w-pinned",
			Title:        "Release Counter",
			Subtitle:     "Pinned dashboard",
			OpenUISource: widgetSrc,
			Revision:     4,
			State:        map[string]any{"count": 3},
			Pinned:       true,
		},
		{
			ID:           "w-hidden",
			Title:        "Unpinned Draft",
			OpenUISource: `root = Text("Hidden widget")`,
			Revision:     1,
			Pinned:       false,
		},
	}, nil)

	tt := ui.NewTester(func() {
		HomePanelView(HomePanelProps{
			Tokens:        testBotsTokens(),
			Module:        mod,
			WidgetsSignal: widgetsSig,
			OnWidgetAction: func(botID string, w bothome.HomeWidgetRecord, ev openui.ActionEvent) {
				actionBot, actionWidgetID, actionType = botID, w.ID, ev.Type
			},
			OnWidgetEdit: func(botID, widgetID, fieldKey string, value any, expectedRev int64) {
				editBot, editWidgetID, editField, editVal, editRev = botID, widgetID, fieldKey, value, expectedRev
			},
			OnWidgetDelete: func(botID, widgetID string) {
				deletedBot, deletedWidgetID = botID, widgetID
			},
		})
	}, 620, 960)
	defer tt.Close()
	tt.Frame()

	if !tt.HasText("WIDGETS") || !tt.HasText("Release Counter") || !tt.HasText("Count: 3") {
		t.Fatalf("expected pinned widget hydrated with state count=3, texts=%v", tt.Texts())
	}
	if tt.HasText("Unpinned Draft") || tt.HasText("Hidden widget") {
		t.Fatalf("unpinned widget must not render in pinned strip, texts=%v", tt.Texts())
	}

	if err := tt.Click("Increment"); err != nil {
		t.Fatalf("click Increment: %v", err)
	}
	tt.Frame()
	if !tt.HasText("Count: 4") {
		t.Fatalf("expected Count: 4 after Increment, texts=%v", tt.Texts())
	}
	if editBot != "bot-1" || editWidgetID != "w-pinned" || editField != "count" || editVal != float64(4) || editRev != 4 {
		t.Fatalf("OnWidgetEdit mismatch: bot=%q id=%q field=%q val=%#v rev=%d",
			editBot, editWidgetID, editField, editVal, editRev)
	}

	if err := tt.Click("Sync now"); err != nil {
		t.Fatalf("click Sync now: %v", err)
	}
	tt.Frame()
	if actionBot != "bot-1" || actionWidgetID != "w-pinned" || actionType != "continue_conversation" {
		t.Fatalf("OnWidgetAction mismatch: bot=%q id=%q type=%q", actionBot, actionWidgetID, actionType)
	}

	if err := tt.Click("Delete widget w-pinned"); err != nil {
		t.Fatalf("click Delete widget: %v", err)
	}
	tt.Frame()
	if deletedBot != "bot-1" || deletedWidgetID != "w-pinned" {
		t.Fatalf("OnWidgetDelete mismatch: bot=%q id=%q", deletedBot, deletedWidgetID)
	}
	widgetsSig.Set([]bothome.HomeWidgetRecord{
		{
			ID:           "w-updated",
			Title:        "Deploy Health",
			OpenUISource: `root = Text("All green")`,
			Revision:     1,
			Pinned:       true,
		},
	})
	tt.Frame()
	if !tt.HasText("Deploy Health") || !tt.HasText("All green") {
		t.Fatalf("expected reactive WidgetsSignal update to render Deploy Health, texts=%v", tt.Texts())
	}
	assertBotsReactiveClean(t, tt)

	zhToks := testBotsTokens()
	zhToks.Locale = config.LocaleZhCN
	ttEmpty := ui.NewTester(func() {
		WidgetsStripView(WidgetsStripProps{
			Tokens:    zhToks,
			Module:    mod,
			BotID:     "bot-1",
			ShowEmpty: true,
		})
	}, 420, 320)
	defer ttEmpty.Close()
	ttEmpty.Frame()
	if !ttEmpty.HasText("小组件") || !ttEmpty.HasText("暂无置顶小组件。") {
		t.Fatalf("expected localized zh-CN widgets strip empty state, texts=%v", ttEmpty.Texts())
	}
	for _, txt := range ttEmpty.Texts() {
		if strings.Contains(txt, "机器人") {
			t.Fatalf("widgets strip must never contain 机器人, got %q", txt)
		}
	}
	assertBotsReactiveClean(t, ttEmpty)
}

func TestBotWizardAndSettingsAGUIConnectionControls(t *testing.T) {
	var created CreateBotRequest
	var probed BotModelsRequest
	var saved BotSettingsData
	mod := NewModule(&CallbackActions{
		OnCreateBot: func(req CreateBotRequest) {
			created = req
		},
		OnRequestBotModelsWithProbe: func(req BotModelsRequest) {
			probed = req
		},
		OnSaveBotSettings: func(data BotSettingsData) {
			saved = data
		},
	})

	ttWiz := ui.NewTester(func() {
		CreationWizardView(WizardProps{Tokens: testBotsTokens(), Module: mod})
	}, 640, 820)
	defer ttWiz.Close()
	ttWiz.Frame()

	if err := ttWiz.Click("Wizard bot name"); err != nil {
		t.Fatalf("focus bot name: %v", err)
	}
	ttWiz.Type("Remote Agent")
	if err := ttWiz.Click("Wizard agent agui"); err != nil {
		t.Fatalf("select agui agent: %v", err)
	}
	ttWiz.Frame()

	if err := ttWiz.Click("Submit new bot"); err != nil {
		t.Fatalf("submit without URL: %v", err)
	}
	ttWiz.Frame()
	if created.Name != "" {
		t.Fatalf("submit without AG-UI URL must be blocked, got %+v", created)
	}

	if err := ttWiz.Click("AG-UI endpoint URL"); err != nil {
		t.Fatalf("focus AG-UI endpoint: %v", err)
	}
	ttWiz.Type("http://127.0.0.1:8787/agui")
	if err := ttWiz.Click("AG-UI auth header"); err != nil {
		t.Fatalf("focus AG-UI auth header: %v", err)
	}
	ttWiz.Type("X-Agent-Key")
	if err := ttWiz.Click("AG-UI auth token"); err != nil {
		t.Fatalf("focus AG-UI auth token: %v", err)
	}
	ttWiz.Type("secret-agui-tok")
	ttWiz.Frame()

	if err := ttWiz.Click("Test AG-UI endpoint"); err != nil {
		t.Fatalf("click Test AG-UI endpoint: %v", err)
	}
	ttWiz.Frame()
	if probed.Agent != "agui" || probed.Endpoint != "http://127.0.0.1:8787/agui" ||
		probed.AuthHeader != "X-Agent-Key" || probed.AuthToken != "secret-agui-tok" || !probed.Force {
		t.Fatalf("unexpected AG-UI probe request: %+v", probed)
	}

	if err := ttWiz.Click("Submit new bot"); err != nil {
		t.Fatalf("submit AG-UI bot: %v", err)
	}
	ttWiz.Frame()
	if created.Agent != "agui" || created.AGUIEndpoint != "http://127.0.0.1:8787/agui" ||
		created.AGUIAuthHeader != "X-Agent-Key" || created.AGUIAuthToken != "secret-agui-tok" {
		t.Fatalf("unexpected CreateBotRequest: %+v", created)
	}
	assertBotsReactiveClean(t, ttWiz)

	modSet := NewModule(&CallbackActions{
		OnSaveBotSettings: func(data BotSettingsData) {
			saved = data
		},
	})
	modSet.State.SelectedBotID.Set("bot-agui")
	modSet.State.SettingsPage.Set("agent")
	modSet.State.Settings.Set(BotSettingsData{
		BotID:            "bot-agui",
		Name:             "Remote Agent",
		Agent:            "agui",
		AGUIEndpoint:     "https://agent.example.com/agui",
		AGUIAuthHeader:   "X-Agent-Key",
		AGUIHasAuthToken: true,
		PermissionMode:   "ask",
	})
	ttSet := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: testBotsTokens(), Module: modSet})
	}, 520, 820)
	defer ttSet.Close()
	ttSet.Frame()

	if !ttSet.HasText("Token saved in keystore") {
		t.Fatalf("expected saved token badge in AG-UI bot settings, texts=%v", ttSet.Texts())
	}
	if err := ttSet.Click("Clear AG-UI token"); err != nil {
		t.Fatalf("click Clear AG-UI token: %v", err)
	}
	ttSet.Frame()
	if err := ttSet.Click("Save bot model"); err != nil {
		t.Fatalf("click Save agent settings: %v", err)
	}
	ttSet.Frame()
	if !saved.ClearAGUIAuthToken || saved.Agent != "agui" || saved.AGUIEndpoint != "https://agent.example.com/agui" {
		t.Fatalf("unexpected saved AG-UI settings: %+v", saved)
	}
	assertBotsReactiveClean(t, ttSet)
}

func TestPiBotSettingsConstrainsPermissionsToFullAccess(t *testing.T) {
	var saved BotSettingsData
	mod := NewModule(&CallbackActions{
		OnSaveBotSettings: func(data BotSettingsData) {
			saved = data
		},
	})
	mod.State.SelectedBotID.Set("bot-pi")
	mod.State.SettingsOpen.Set(true)
	mod.State.SettingsPage.Set("permissions")
	mod.State.Settings.Set(BotSettingsData{
		BotID:          "bot-pi",
		Name:           "Pi Bot",
		Agent:          "pi",
		PermissionMode: "ask",
	})

	tt := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: testBotsTokens(), Module: mod})
	}, 520, 820)
	defer tt.Close()
	tt.Frame()

	for _, forbidden := range []string{"Permission ask", "Permission accept-edits", "Permission auto", "Permission own"} {
		if _, ok := tt.Find(forbidden); ok {
			t.Fatalf("Pi bot permissions page must not offer %q", forbidden)
		}
	}
	if _, ok := tt.Find("Permission full-access"); !ok {
		t.Fatal("Pi bot permissions page must offer Permission full-access")
	}

	mod.State.Settings.Set(BotSettingsData{
		BotID:          "bot-pi",
		Name:           "Pi Bot",
		Agent:          "codex",
		PermissionMode: "ask",
	})
	mod.State.SettingsPage.Set("agent")
	tt.Frame()
	if err := tt.Click("Select agent pi"); err != nil {
		t.Fatalf("switch bot agent to pi: %v", err)
	}
	tt.Frame()
	if saved.Agent != "pi" || saved.PermissionMode != "full-access" {
		t.Fatalf("switching bot to pi must coerce permission to full-access, got agent=%q perm=%q",
			saved.Agent, saved.PermissionMode)
	}
	assertBotsReactiveClean(t, tt)
}

func TestBotWizardAndSettingsWorkEnvFlow(t *testing.T) {
	var created CreateBotRequest
	var saved BotSettingsData
	var discovered []string
	var copiedText string

	mod := NewModule(&CallbackActions{
		OnCreateBot: func(req CreateBotRequest) { created = req },
		OnSaveBotSettings: func(data BotSettingsData) {
			saved = data
		},
		OnDiscoverRuntimeEnvs: func(envID, wd string) {
			discovered = append(discovered, envID+"|"+wd)
		},
		OnBrowseFolder: func(_ string, onPicked func(string)) {
			onPicked(`\\wsl.localhost\Ubuntu-24.04\home\xu\auto-picked`)
		},
		OnCopyText: func(text, _ string) {
			copiedText = text
		},
	})
	mod.State.WorkEnvs.Set([]BotEnvOption{
		{ID: "wsl:Ubuntu-24.04", Label: "WSL2 · Ubuntu-24.04", Detail: "Running"},
	})
	mod.State.RuntimeEnvs.Set([]BotRuntimeEnvOption{
		{Spec: "conda:ml", Kind: "conda", Label: "conda: ml", Detail: "/home/xu/miniconda3/envs/ml"},
		{Spec: "uv:/home/xu/proj/.venv", Kind: "uv", Label: "uv (.venv)", Detail: "/home/xu/proj/.venv"},
	})

	ttWiz := ui.NewTester(func() {
		CreationWizardView(WizardProps{Tokens: testBotsTokens(), Module: mod})
	}, 580, 900)
	defer ttWiz.Close()
	ttWiz.Frame()

	draft := mod.State.ensureWizardDraft(BuiltInTemplates())
	draft.name.Set("ML Helper")
	draft.envID.Set("wsl:Ubuntu-24.04")
	draft.workingDir.Set("/home/xu/proj")
	draft.runtimeEnv.Set("conda:ml")
	ttWiz.Frame()

	if err := ttWiz.Click("Submit new bot"); err != nil {
		t.Fatalf("submit wizard: %v", err)
	}
	ttWiz.Frame()
	if created.EnvID != "wsl:Ubuntu-24.04" || created.WorkingDir != "/home/xu/proj" || created.RuntimeEnv != "conda:ml" {
		t.Fatalf("wizard CreateBotRequest work env = %+v", created)
	}

	mod.State.SelectedBotID.Set("bot-env")
	mod.State.SettingsOpen.Set(true)
	mod.State.SettingsPage.Set("root")
	mod.State.Settings.Set(BotSettingsData{
		BotID:      "bot-env",
		Folder:     `D:\data\bots\ml-helper`,
		Name:       "ML Helper",
		Agent:      "pi",
		EnvID:      "wsl:Ubuntu-24.04",
		WorkingDir: "/home/xu/proj",
		RuntimeEnv: "conda:ml",
	})

	ttSet := ui.NewTester(func() {
		SettingsView(SettingsProps{Tokens: testBotsTokens(), Module: mod})
	}, 520, 860)
	defer ttSet.Close()
	ttSet.Frame()

	if !ttSet.HasText("bot-env") {
		t.Fatalf("settings root must display Bot ID, texts=%v", ttSet.Texts())
	}
	if err := ttSet.Click("Copy Bot ID"); err != nil {
		t.Fatalf("click Copy Bot ID: %v", err)
	}
	ttSet.Frame()
	if copiedText != "bot-env" {
		t.Fatalf("Copy Bot ID copied %q, want bot-env", copiedText)
	}

	if err := ttSet.Click("Settings Working Environment"); err != nil {
		t.Fatalf("open Working Environment settings page: %v", err)
	}
	ttSet.Frame()
	if mod.State.SettingsPage.Peek() != "environment" {
		t.Fatalf("SettingsPage = %q, want environment", mod.State.SettingsPage.Peek())
	}
	if len(discovered) == 0 || discovered[len(discovered)-1] != "wsl:Ubuntu-24.04|/home/xu/proj" {
		t.Fatalf("expected DiscoverRuntimeEnvs on open, got %v", discovered)
	}

	if err := ttSet.Click("Select bot runtime environment"); err != nil {
		t.Fatalf("open runtime env dropdown: %v", err)
	}
	ttSet.Frame()
	if err := ttSet.Click("uv (.venv)"); err != nil {
		t.Fatalf("select uv (.venv): %v", err)
	}
	ttSet.Frame()
	if err := ttSet.Click("Save bot working environment"); err != nil {
		t.Fatalf("save bot working environment: %v", err)
	}
	ttSet.Frame()
	if saved.EnvID != "wsl:Ubuntu-24.04" || saved.WorkingDir != "/home/xu/proj" || saved.RuntimeEnv != "uv:/home/xu/proj/.venv" {
		t.Fatalf("saved BotSettingsData work env = %+v", saved)
	}

	mod.State.SelectedBotID.Set("bot-auto-wsl")
	mod.State.Settings.Set(BotSettingsData{
		BotID: "bot-auto-wsl",
		Name:  "Auto WSL",
		Agent: "pi",
		EnvID: "",
	})
	mod.State.SettingsPage.Set("environment")
	ttSet.Frame()
	if err := ttSet.Click("Browse bot working directory"); err != nil {
		t.Fatalf("click Browse bot working directory: %v", err)
	}
	ttSet.Frame()
	if err := ttSet.Click("Save bot working environment"); err != nil {
		t.Fatalf("save after WSL UNC browse: %v", err)
	}
	ttSet.Frame()
	if saved.EnvID != "wsl:Ubuntu-24.04" || saved.WorkingDir != "/home/xu/auto-picked" {
		t.Fatalf("browsing WSL UNC must auto-select WSL env and POSIX path, got %+v", saved)
	}
	assertBotsReactiveClean(t, ttSet)
}
