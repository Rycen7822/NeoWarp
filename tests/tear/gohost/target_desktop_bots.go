package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/desktop"
	botsui "github.com/Rycen7822/NeoWarp/internal/desktop/bots"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	termcontract "github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui"
)

var (
	ghosttyOnce sync.Once
	ghosttyErr  error
)

func ensureGhosttyLoaded() error {
	ghosttyOnce.Do(func() {
		ghosttyErr = terminal.Load()
	})
	return ghosttyErr
}

type noopPipeConn struct {
	pr *io.PipeReader
	pw *io.PipeWriter
}

func newNoopPipeConn() *noopPipeConn {
	pr, pw := io.Pipe()
	return &noopPipeConn{pr: pr, pw: pw}
}

func (p *noopPipeConn) Read(b []byte) (int, error) {
	return p.pr.Read(b)
}

func (p *noopPipeConn) Write(b []byte) (int, error) {
	return len(b), nil
}

func (p *noopPipeConn) Close() error {
	_ = p.pw.Close()
	return p.pr.Close()
}

type desktopBotsTarget struct {
	dir     string
	ownDir  bool
	shell   *desktop.Shell
	tester  *ui.Tester
	bugMode string
}

type desktopBotsAction struct {
	Op       string `json:"op"`
	Mode     string `json:"mode,omitempty"`
	Name     string `json:"name,omitempty"`
	Agent    string `json:"agent,omitempty"`
	Purpose  string `json:"purpose,omitempty"`
	ChatText string `json:"chatText,omitempty"`
}

type desktopBotsReply struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error,omitempty"`
	BotCount    int    `json:"botCount"`
	WizardOpen  bool   `json:"wizardOpen"`
	KickoffOpen bool   `json:"kickoffOpen"`
	ChatTabID   string `json:"chatTabId,omitempty"`
	ChatRows    int    `json:"chatRows,omitempty"`
}

type desktopBotsSnap struct {
	BotsEnabled    bool     `json:"botsEnabled"`
	LeftPane       string   `json:"leftPane"`
	WizardOpen     bool     `json:"wizardOpen"`
	KickoffActive  bool     `json:"kickoffActive"`
	KickoffError   string   `json:"kickoffError"`
	BotNames       []string `json:"botNames"`
	BasicModeClean bool     `json:"basicModeClean"`
	ChatTabCount   int      `json:"chatTabCount"`
	ActiveChatRows int      `json:"activeChatRows"`
}

func init() {
	registerTarget("desktop_bots", openDesktopBotsTarget)
}

func openDesktopBotsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, fmt.Errorf("load ghostty vt: %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	termDir := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(termDir, 0o755); err != nil {
		return nil, err
	}
	bin, err := resolveTestDaemonBinary()
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	spawner := func(_ context.Context, dataDir string, endpoint ipc.Endpoint) (io.Closer, error) {
		args := []string{"-data-dir", dataDir, "-idle-timeout", "2m"}
		if endpoint.Kind == ipc.TransportNamedPipe {
			args = append(args, "-pipe", endpoint.Address)
		} else {
			args = append(args, "-socket", endpoint.Address)
		}
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "NEOWARP_DISABLE_LIVE_ADAPTERS=1")
		procutil.HideWindow(cmd)
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		done := make(chan struct{})
		go func() {
			_ = cmd.Wait()
			close(done)
		}()
		return &simpleProcCloser{cmd: cmd, done: done}, nil
	}
	sh, err := desktop.NewShell(desktop.ShellConfig{
		AppVersion:    "tear-test",
		DataDir:       dir,
		TerminalDir:   termDir,
		InitialMode:   desktop.ModeTerminal,
		DaemonSpawner: spawner,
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
	tt := ui.NewTester(sh.View, 1280, 800)
	tt.Frame()
	return &desktopBotsTarget{
		dir:     dir,
		ownDir:  ownDir,
		shell:   sh,
		tester:  tt,
		bugMode: req.Bug,
	}, nil
}

func (t *desktopBotsTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a desktopBotsAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "enable_bots":
		if err := t.shell.SetBotsEnabled(true); err != nil {
			return desktopBotsReply{OK: false, Error: err.Error()}, nil
		}
		t.shell.OpenLeftPane(desktop.LeftBots)
		t.tester.Frame()
		return t.reply(true, "", "", 0), nil

	case "disable_bots":
		if err := t.shell.SetBotsEnabled(false); err != nil {
			return desktopBotsReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.reply(true, "", "", 0), nil

	case "open_wizard":
		if err := t.tester.Click("Create new bot"); err != nil {
			return desktopBotsReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		return t.reply(true, "", "", 0), nil

	case "submit_template_bot":
		if err := t.tester.Click("Wizard mode template"); err != nil {
			return desktopBotsReply{OK: false, Error: err.Error()}, nil
		}
		t.tester.Frame()
		if err := t.tester.Click("Submit new bot"); err != nil {
			return desktopBotsReply{OK: false, Error: err.Error()}, nil
		}
		t.waitForKickoffSettled()
		return t.reply(true, "", "", 0), nil

	case "submit_direct_bot":
		mod := t.shell.ADE().BotsModule()
		if mod == nil {
			return desktopBotsReply{OK: false, Error: "bots module nil"}, nil
		}
		if mod.Actions == nil {
			return desktopBotsReply{OK: false, Error: "bots actions nil"}, nil
		}
		mod.Actions.CreateBot(botsui.CreateBotRequest{
			Mode:    "blank",
			Name:    strings.TrimSpace(a.Name),
			Agent:   a.Agent,
			Purpose: a.Purpose,
		})
		t.waitForKickoffSettled()
		return t.reply(true, "", "", 0), nil

	case "open_chat_and_send":
		tabID := t.shell.OpenChatTab("Tear Chat")
		t.tester.Frame()
		sess := t.shell.ChatSessionForTab(tabID)
		rows := 0
		if sess != nil {
			sess.Draft.Set(a.ChatText)
			t.tester.Frame()
			_ = t.tester.Click("Send message")
			t.tester.Frame()
			rows = len(sess.Rows.Peek())
		}
		return t.reply(true, "", tabID, rows), nil

	case "close_active_chat":
		if tabID := t.shell.ActiveChatTabID(); tabID != "" {
			t.shell.CloseChatTab(tabID)
		}
		t.tester.Frame()
		return t.reply(true, "", "", 0), nil

	default:
		return nil, fmt.Errorf("unknown desktop_bots op %q", a.Op)
	}
}

func (t *desktopBotsTarget) waitForKickoffSettled() {
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		t.tester.Frame()
		mod := t.shell.ADE().BotsModule()
		if mod == nil {
			return
		}
		k := mod.State.Kickoff.Peek()
		if !k.Active || k.ErrorText != "" {
			t.tester.Frame()
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.tester.Frame()
}

func (t *desktopBotsTarget) reply(ok bool, errText, tabID string, chatRows int) desktopBotsReply {
	mod := t.shell.ADE().BotsModule()
	botCount := 0
	wizOpen := false
	kickOpen := false
	if mod != nil {
		botCount = len(mod.State.Bots.Peek())
		wizOpen = mod.State.WizardOpen.Peek()
		kickOpen = mod.State.Kickoff.Peek().Active
	}
	return desktopBotsReply{
		OK:          ok,
		Error:       errText,
		BotCount:    botCount,
		WizardOpen:  wizOpen,
		KickoffOpen: kickOpen,
		ChatTabID:   tabID,
		ChatRows:    chatRows,
	}
}

func (t *desktopBotsTarget) Observe(_ context.Context) (any, error) {
	t.tester.Frame()
	mod := t.shell.ADE().BotsModule()
	names := []string{}
	wizOpen := false
	kickActive := false
	kickErr := ""
	if mod != nil {
		for _, b := range mod.State.Bots.Peek() {
			names = append(names, b.Name)
		}
		sort.Strings(names)
		wizOpen = mod.State.WizardOpen.Peek()
		kick := mod.State.Kickoff.Peek()
		kickActive = kick.Active
		kickErr = kick.ErrorText
	}
	activeRows := 0
	if activeTab := t.shell.ActiveChatTabID(); activeTab != "" {
		if sess := t.shell.ChatSessionForTab(activeTab); sess != nil {
			activeRows = len(sess.Rows.Peek())
		}
	}
	return desktopBotsSnap{
		BotsEnabled:    t.shell.BotsEnabled(),
		LeftPane:       string(t.shell.LeftPane()),
		WizardOpen:     wizOpen,
		KickoffActive:  kickActive,
		KickoffError:   kickErr,
		BotNames:       names,
		BasicModeClean: t.shell.ADEDiagnostics().BasicModeClean,
		ChatTabCount:   len(t.shell.ChatTabIDs()),
		ActiveChatRows: activeRows,
	}, nil
}

func (t *desktopBotsTarget) Close() error {
	if t.tester != nil {
		t.tester.Close()
		t.tester = nil
	}
	var err error
	if t.shell != nil {
		err = t.shell.Close()
		t.shell = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}
