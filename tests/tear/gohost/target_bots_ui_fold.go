package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/egoist/mygo/ui"
)

func init() {
	registerTarget("bots_ui_fold_wizard", newBotsUIFoldTarget)
}

type botsUIFoldAction struct {
	Op          string `json:"op"`
	Mode        string `json:"mode,omitempty"`
	ApprovalCnt int    `json:"approvalCount,omitempty"`
	ItemCnt     int    `json:"itemCount,omitempty"`
	Expanded    bool   `json:"expanded,omitempty"`
}

type botsUIFoldReply struct {
	OK                   bool   `json:"ok"`
	Error                string `json:"error,omitempty"`
	ValidationVisible    bool   `json:"validationVisible"`
	SubmittedCount       int    `json:"submittedCount"`
	FoldVisible          int    `json:"foldVisible"`
	FoldHidden           int    `json:"foldHidden"`
	FoldApprovalsVisible int    `json:"foldApprovalsVisible"`
	UntrackedCount       int    `json:"untrackedCount"`
	OwnedWritesCount     int    `json:"ownedWritesCount"`
	StaticEffectsCount   int    `json:"staticEffectsCount"`
}

type botsUIFoldSnap struct {
	WizardOpen  bool `json:"wizardOpen"`
	BotsMounted bool `json:"botsMounted"`
}

type foldSpyBotActions struct {
	botsui.CallbackActions
	mu        sync.Mutex
	submitted []botsui.CreateBotRequest
}

func (s *foldSpyBotActions) CreateBot(req botsui.CreateBotRequest) {
	s.mu.Lock()
	s.submitted = append(s.submitted, req)
	s.mu.Unlock()
}

type botsUIFoldTarget struct {
	mu      sync.Mutex
	dir     string
	ownDir  bool
	bugMode string
	shell   *desktop.Shell
	tester  *ui.Tester
	spy     *foldSpyBotActions
}

func newBotsUIFoldTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "ws")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	spy := &foldSpyBotActions{}
	st := config.DefaultSettings()
	st.BotsEnabled = true
	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:  "tear-bots-ui-fold",
		DataDir:     dir,
		TerminalDir: termDir,
		Settings:    &st,
		InitialMode: desktop.ModeTerminal,
		BotsActions: spy,
		ConnFactory: func(_ context.Context, _ termcontract.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			return newNoopPipeConn(), nil
		},
	})
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	sh.OpenLeftPane(desktop.LeftBots)
	uiThreadMu.Lock()
	tt := ui.NewTester(sh.View, 1440, 860)
	tt.Frame()
	uiThreadMu.Unlock()
	return &botsUIFoldTarget{
		dir:     dir,
		ownDir:  ownDir,
		bugMode: req.Bug,
		shell:   sh,
		tester:  tt,
		spy:     spy,
	}, nil
}

func (t *botsUIFoldTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	var a botsUIFoldAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	mod := t.shell.ADE().BotsModule()
	if mod == nil {
		return botsUIFoldReply{OK: false, Error: "bots module nil"}, nil
	}

	switch a.Op {
	case "open_wizard":
		mod.State.WizardOpen.Set(true)
		t.tester.Frame()
		return t.makeReply(true, ""), nil

	case "close_wizard":
		mod.State.WizardOpen.Set(false)
		t.tester.Frame()
		return t.makeReply(true, ""), nil

	case "wizard_switch_mode":
		if err := t.tester.Click("Wizard mode " + a.Mode); err != nil {
			return botsUIFoldReply{OK: false, Error: "click mode: " + err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(true, ""), nil

	case "wizard_submit":
		if err := t.tester.Click("Submit new bot"); err != nil {
			return botsUIFoldReply{OK: false, Error: "click Submit new bot: " + err.Error()}, nil
		}
		t.tester.Frame()
		return t.makeReply(true, ""), nil

	case "check_needs_you_fold":
		rows := make([]botsui.NeedRow, 0, a.ApprovalCnt+a.ItemCnt)
		for i := 0; i < a.ApprovalCnt; i++ {
			rows = append(rows, botsui.NeedRow{
				Key:        fmt.Sprintf("app-%d", i),
				Kind:       botsui.NeedApproval,
				Title:      fmt.Sprintf("Approval %d", i),
				ApprovalID: fmt.Sprintf("req-%d", i),
			})
		}
		for i := 0; i < a.ItemCnt; i++ {
			rows = append(rows, botsui.NeedRow{
				Key:    fmt.Sprintf("item-%d", i),
				Kind:   botsui.NeedItem,
				Title:  fmt.Sprintf("Item %d", i),
				ItemID: fmt.Sprintf("it-%d", i),
			})
		}
		fold := botsui.ComputeNeedsYouFold(rows, a.Expanded, "", false)
		if t.bugMode == "corrupt_fold" && len(fold.Visible) > 0 {
			fold.Hidden++
		}
		appVis := 0
		for _, v := range fold.Visible {
			if v.Kind == botsui.NeedApproval {
				appVis++
			}
		}
		rep := t.makeReply(true, "")
		rep.FoldVisible = len(fold.Visible)
		rep.FoldHidden = fold.Hidden
		rep.FoldApprovalsVisible = appVis
		return rep, nil

	default:
		return nil, fmt.Errorf("unknown bots_ui_fold_wizard op %q", a.Op)
	}
}

func (t *botsUIFoldTarget) makeReply(ok bool, errText string) botsUIFoldReply {
	t.spy.mu.Lock()
	subCnt := len(t.spy.submitted)
	t.spy.mu.Unlock()
	return botsUIFoldReply{
		OK:                 ok,
		Error:              errText,
		ValidationVisible:  t.tester.HasText("Please enter a bot name."),
		SubmittedCount:     subCnt,
		UntrackedCount:     len(t.tester.Untracked()),
		OwnedWritesCount:   len(t.tester.OwnedWrites()),
		StaticEffectsCount: len(t.tester.StaticEffects()),
	}
}

func (t *botsUIFoldTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()
	t.tester.Frame()
	mod := t.shell.ADE().BotsModule()
	wizOpen := false
	mounted := false
	if mod != nil {
		wizOpen = mod.State.WizardOpen.Peek()
		mounted = mod.IsMounted()
	}
	return botsUIFoldSnap{
		WizardOpen:  wizOpen,
		BotsMounted: mounted,
	}, nil
}

func (t *botsUIFoldTarget) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	uiThreadMu.Lock()
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	if t.shell != nil {
		_ = t.shell.Close()
		t.shell = nil
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
