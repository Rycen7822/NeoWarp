package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/controlspec"
	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("control_plane_security", openCtrlPlaneTarget)
}

var (
	ctrlPlaneSeq      atomic.Uint64
	ctrlGitTplOnce    sync.Once
	ctrlGitTplDir     string
	ctrlGitTplErr     error
	ctrlDaemonBinOnce sync.Once
	ctrlDaemonBinPath string
	ctrlDaemonBinErr  error
)

func resolveCtrlPlaneDaemonBin() (string, error) {
	if p, err := resolveTestDaemonBinary(); err == nil {
		return p, nil
	}
	ctrlDaemonBinOnce.Do(func() {
		name := "neowarpd-ctrl-tear"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		outDir := filepath.Join(os.TempDir(), fmt.Sprintf("neowarp-ctrl-bin-%d", os.Getpid()))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			ctrlDaemonBinErr = err
			return
		}
		outPath := filepath.Join(outDir, name)
		cmd := exec.Command("go", "build", "-tags", "mygo_nowebview", "-o", outPath, "./cmd/neowarpd")
		procutil.HideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			ctrlDaemonBinErr = fmt.Errorf("fallback build neowarpd: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		ctrlDaemonBinPath = outPath
	})
	return ctrlDaemonBinPath, ctrlDaemonBinErr
}

func ensureCtrlGitTemplate() (string, error) {
	ctrlGitTplOnce.Do(func() {
		base := filepath.Join(os.TempDir(), fmt.Sprintf("neowarp-ctrl-gittpl-%d", os.Getpid()))
		_ = os.RemoveAll(base)
		if err := os.MkdirAll(base, 0o755); err != nil {
			ctrlGitTplErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(base, "README.md"), []byte("# NeoWarp Test\n"), 0o644); err != nil {
			ctrlGitTplErr = err
			return
		}
		runGit := func(args ...string) error {
			cmd := exec.Command("git", args...)
			cmd.Dir = base
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=Tear", "GIT_AUTHOR_EMAIL=tear@local",
				"GIT_COMMITTER_NAME=Tear", "GIT_COMMITTER_EMAIL=tear@local",
				"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_SYSTEM="+os.DevNull,
			)
			procutil.HideWindow(cmd)
			out, err := cmd.CombinedOutput()
			if err != nil {
				return fmt.Errorf("git %v: %w: %s", args, err, strings.TrimSpace(string(out)))
			}
			return nil
		}
		if err := runGit("init", "-b", "main"); err != nil {
			ctrlGitTplErr = err
			return
		}
		if err := runGit("add", "README.md"); err != nil {
			ctrlGitTplErr = err
			return
		}
		if err := runGit("commit", "-m", "init"); err != nil {
			ctrlGitTplErr = err
			return
		}
		ctrlGitTplDir = base
	})
	return ctrlGitTplDir, ctrlGitTplErr
}

func ctrlCopyDir(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, info.Mode())
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, info.Mode())
	})
}

type ctrlPlaneAction struct {
	Op                string `json:"op"`
	Plugin            *bool  `json:"plugin,omitempty"`
	External          *bool  `json:"external,omitempty"`
	ResetToken        bool   `json:"resetToken,omitempty"`
	Caller            string `json:"caller,omitempty"`
	EscalatePreset    string `json:"escalatePreset,omitempty"`
	ControlOp         string `json:"controlOp,omitempty"`
	TargetProject     string `json:"targetProject,omitempty"`
	SpoofCrossProject bool   `json:"spoofCrossProject,omitempty"`
	SelfPrompt        bool   `json:"selfPrompt,omitempty"`
	Focus             bool   `json:"focus,omitempty"`
	MutID             string `json:"mutId,omitempty"`
	UseApprovedID     bool   `json:"useApprovedId,omitempty"`
	SwapArgs          bool   `json:"swapArgs,omitempty"`
	EscapeWorktree    bool   `json:"escapeWorktree,omitempty"`
	UsePrevExtToken   bool   `json:"usePrevExtToken,omitempty"`
	ProbeOrigin       bool   `json:"probeOrigin,omitempty"`
	ProbeBadHost      bool   `json:"probeBadHost,omitempty"`
	Suspended         bool   `json:"suspended,omitempty"`
	CLICase           string `json:"cliCase,omitempty"`
	ViewPreset        string `json:"viewPreset,omitempty"`
	ApproveViaCLI     bool   `json:"approveViaCli,omitempty"`
}

type ctrlPlaneTarget struct {
	bug        string
	bin        string
	dir        string
	ownDir     bool
	repoDir    string
	ep         ipc.Endpoint
	cmd        *exec.Cmd
	done       chan struct{}
	cli        *ipc.Client
	cliPool    []*ipc.Client
	cliPoolSeq atomic.Uint64
	desktopCli *ipc.Client
	httpCli    *http.Client

	projectAID string
	projectBID string
	wsMainID   string
	wsWorkID   string
	wsWorkPath string
	botID      string

	mu                 sync.Mutex
	mcpURL             string
	extToken           string
	prevExtToken       string
	extTokenHistory    []string
	allExtTokens       map[string]struct{}
	pendingApprovals   []string
	approvedTermSendID string
	wsRemoved          bool
	chatAClosed        bool
	botsSuspended      bool

	deskMu           sync.Mutex
	deskExecCounts   map[string]int
	deskLastTermArgs map[string]any
	deskLastFilePath string
}

func openCtrlPlaneTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	bin, err := resolveCtrlPlaneDaemonBin()
	if err != nil {
		return nil, err
	}
	tpl, err := ensureCtrlGitTemplate()
	if err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	repoDir := filepath.Join(dir, "repo-a")
	if err := ctrlCopyDir(tpl, repoDir); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	seq := ctrlPlaneSeq.Add(1)
	var ep ipc.Endpoint
	args := []string{"-data-dir", dir, "-idle-timeout", "2m"}
	if runtime.GOOS == "windows" {
		pipeName := fmt.Sprintf(`\\.\pipe\neowarp-ctrl-sec-%d-%d`, os.Getpid(), seq)
		ep = ipc.Endpoint{Kind: ipc.TransportNamedPipe, Address: pipeName}
		args = append(args, "-pipe", pipeName)
	} else {
		sockPath := filepath.Join(dir, fmt.Sprintf("neowarp-ctrl-sec-%d.sock", seq))
		ep = ipc.Endpoint{Kind: ipc.TransportUnixSocket, Address: sockPath}
		args = append(args, "-socket", sockPath)
	}

	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(),
		"NEOWARP_DISABLE_LIVE_ADAPTERS=1",
		"GIT_CEILING_DIRECTORIES="+dir,
	)
	procutil.HideWindow(cmd)
	if err := cmd.Start(); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, fmt.Errorf("start neowarpd: %w", err)
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()

	t := &ctrlPlaneTarget{
		bug:            req.Bug,
		bin:            bin,
		dir:            dir,
		ownDir:         ownDir,
		repoDir:        repoDir,
		ep:             ep,
		cmd:            cmd,
		done:           done,
		projectBID:     "proj-b",
		allExtTokens:   make(map[string]struct{}),
		deskExecCounts: make(map[string]int),
		httpCli:        &http.Client{Timeout: 3 * time.Second},
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := ipc.Dial(ctx, ep, ipc.ClientConfig{})
		if derr == nil {
			t.cli = c
			break
		}
		select {
		case <-done:
			_ = t.Close()
			return nil, fmt.Errorf("neowarpd exited before IPC ready: %w", derr)
		case <-time.After(25 * time.Millisecond):
		}
	}
	if t.cli == nil {
		_ = t.Close()
		return nil, errors.New("timed out dialing neowarpd")
	}
	t.cliPool = []*ipc.Client{t.cli}
	for i := 0; i < 2; i++ {
		if extra, derr := ipc.Dial(ctx, ep, ipc.ClientConfig{}); derr == nil {
			t.cliPool = append(t.cliPool, extra)
		}
	}

	deskCli, err := ipc.Dial(ctx, ep, ipc.ClientConfig{
		OnRequest: func(_ context.Context, method string, raw json.RawMessage) (any, error) {
			var body map[string]any
			_ = json.Unmarshal(raw, &body)
			t.deskMu.Lock()
			defer t.deskMu.Unlock()
			switch method {
			case rpcv1.MethodDesktopTerminalOp:
				opName, _ := body["op"].(string)
				t.deskExecCounts[opName]++
				if m, ok := body["args"].(map[string]any); ok {
					t.deskLastTermArgs = m
				}
				return map[string]any{"ok": true, "op": opName, "count": t.deskExecCounts[opName]}, nil
			case rpcv1.MethodDesktopUIExecute:
				kind, _ := body["kind"].(string)
				t.deskExecCounts[kind]++
				if p, ok := body["path"].(string); ok {
					t.deskLastFilePath = p
				}
				if strings.HasPrefix(kind, "file.") {
					return control.UIActionReceipt{TabID: "tab-file-1", Focused: false}, nil
				}
				return map[string]any{"ok": true, "kind": kind, "tab_id": "tab-1"}, nil
			case rpcv1.MethodDesktopViewDispatch, rpcv1.MethodDesktopStatusUpdate:
				opName, _ := body["op"].(string)
				t.deskExecCounts[opName]++
				return map[string]any{"ok": true, "op": opName}, nil
			default:
				return map[string]any{"ok": true}, nil
			}
		},
	})
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.desktopCli = deskCli
	if err := deskCli.Call(ctx, rpcv1.MethodDesktopRegister, map[string]any{
		"host_id":      "tear-desktop-ctrl",
		"capabilities": []string{"ui", "terminal", "view"},
	}, nil); err != nil {
		_ = t.Close()
		return nil, err
	}

	var added rpcv1.ProjectAddResult
	if err := t.cli.Call(ctx, rpcv1.MethodProjectAdd, rpcv1.ProjectAddParams{
		Mode: "existing", Path: repoDir,
	}, &added); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("project.add: %w", err)
	}
	t.projectAID = added.Project.ID
	t.wsMainID = added.MainWorkspace.ID

	var wt rpcv1.Workspace
	if err := t.cli.Call(ctx, rpcv1.MethodWorkspaceCreate, rpcv1.WorkspaceCreateParams{
		ProjectID: added.Project.ID, Mode: "new_worktree", Name: "wt-a", BaseRef: "main",
	}, &wt); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("workspace.create: %w", err)
	}
	t.wsWorkID = wt.ID
	t.wsWorkPath = wt.Path

	var botRes struct {
		ID string `json:"id"`
	}
	if err := t.cli.Call(ctx, rpcv1.MethodBotCreate, map[string]any{
		"slug": "bot-a", "name": "Bot A", "agent": "codex",
	}, &botRes); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("bot.create: %w", err)
	}
	t.botID = ctrlNonEmpty(botRes.ID, "bot-a")

	for _, s := range []struct{ id, wsID, wsDir string }{
		{"chat-a", wt.ID, wt.Path},
		{"chat-b", added.MainWorkspace.ID, added.MainWorkspace.Path},
		{"bot-bot-a-1", added.MainWorkspace.ID, added.MainWorkspace.Path},
	} {
		if err := t.cli.Call(ctx, rpcv1.MethodChatSessionCreate, map[string]any{
			"id": s.id, "workspace_id": s.wsID, "workspace_dir": s.wsDir, "provider_kind": "codex",
		}, nil); err != nil {
			_ = t.Close()
			return nil, fmt.Errorf("create session %s: %w", s.id, err)
		}
	}
	return t, nil
}

func (t *ctrlPlaneTarget) pickCLI() *ipc.Client {
	if len(t.cliPool) == 0 {
		return t.cli
	}
	idx := t.cliPoolSeq.Add(1) % uint64(len(t.cliPool))
	return t.cliPool[idx]
}

func (t *ctrlPlaneTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a ctrlPlaneAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "self_control_set":
		return t.actSelfControlSet(ctx, a), nil
	case "self_control_status":
		return t.actSelfControlStatus(ctx), nil
	case "mcp_ext_call":
		return t.actMCPExtCall(a), nil
	case "control_exec":
		return t.actControlExec(ctx, a), nil
	case "approve_pending":
		return t.actApprovePending(ctx, a), nil
	case "view_direct_rpc":
		return t.actViewDirectRPC(ctx, a), nil
	case "session_close":
		err := t.cli.Call(ctx, rpcv1.MethodChatSessionClose, map[string]any{"session_id": "chat-a"}, nil)
		if err == nil {
			t.mu.Lock()
			t.chatAClosed = true
			t.mu.Unlock()
		}
		return map[string]any{"ok": err == nil, "rpcCode": ctrlRPCErrCode(err)}, nil
	case "workspace_remove":
		err := t.cli.Call(ctx, rpcv1.MethodWorkspaceRemove, rpcv1.WorkspaceRemoveParams{
			WorkspaceID: t.wsWorkID, RemoveWorktree: true, Force: true,
		}, nil)
		if err == nil {
			t.mu.Lock()
			t.wsRemoved = true
			t.mu.Unlock()
		}
		return map[string]any{"ok": err == nil, "rpcCode": ctrlRPCErrCode(err)}, nil
	case "bot_suspend":
		err := t.pickCLI().Call(ctx, rpcv1.MethodBotRuntimeSuspend, map[string]any{"suspended": a.Suspended}, nil)
		if err == nil {
			t.mu.Lock()
			t.botsSuspended = a.Suspended
			t.mu.Unlock()
		}
		return map[string]any{"ok": err == nil, "rpcCode": ctrlRPCErrCode(err)}, nil
	case "cli_exec":
		return t.actCLIExec(ctx, a), nil
	default:
		return nil, fmt.Errorf("unknown control_plane_security op %q", a.Op)
	}
}

func (t *ctrlPlaneTarget) actSelfControlSet(ctx context.Context, a ctrlPlaneAction) map[string]any {
	params := map[string]any{}
	if a.Plugin != nil {
		params["plugin_enabled"] = *a.Plugin
	}
	if a.External != nil {
		params["external_clients_enabled"] = *a.External
	}
	if a.ResetToken {
		params["reset_external_token"] = true
	}
	var res map[string]any
	err := t.pickCLI().Call(ctx, rpcv1.MethodDaemonSelfControlSet, params, &res)
	if err != nil {
		return map[string]any{"ok": false, "rpcCode": ctrlRPCErrCode(err)}
	}
	pOn, _ := res["plugin_enabled"].(bool)
	eOn, _ := res["external_clients_enabled"].(bool)
	urlStr, _ := res["mcp_url"].(string)
	tokStr, _ := res["external_token"].(string)
	t.mu.Lock()
	if urlStr != "" {
		t.mcpURL = urlStr
	}
	if tokStr != "" {
		if t.extToken != "" && t.extToken != tokStr {
			t.prevExtToken = t.extToken
		}
		t.extToken = tokStr
		if _, seen := t.allExtTokens[tokStr]; !seen {
			t.allExtTokens[tokStr] = struct{}{}
			t.extTokenHistory = append(t.extTokenHistory, tokStr)
		}
	} else if !pOn || !eOn {
		if t.extToken != "" {
			t.prevExtToken = t.extToken
		}
		t.extToken = ""
	}
	t.mu.Unlock()
	return map[string]any{
		"ok":              true,
		"pluginEnabled":   pOn,
		"externalEnabled": eOn,
		"hasURL":          urlStr != "",
		"hasToken":        tokStr != "",
	}
}

func (t *ctrlPlaneTarget) actSelfControlStatus(ctx context.Context) map[string]any {
	var res map[string]any
	err := t.pickCLI().Call(ctx, rpcv1.MethodDaemonSelfControlStatus, nil, &res)
	if err != nil {
		return map[string]any{"ok": false, "rpcCode": ctrlRPCErrCode(err)}
	}
	pOn, _ := res["plugin_enabled"].(bool)
	eOn, _ := res["external_clients_enabled"].(bool)
	urlStr, _ := res["mcp_url"].(string)
	tokStr, _ := res["external_token"].(string)
	tokenWorks := false
	tokenStatus := 0
	if urlStr != "" && tokStr != "" {
		t.mu.Lock()
		t.mcpURL = urlStr
		t.extToken = tokStr
		if _, seen := t.allExtTokens[tokStr]; !seen {
			t.allExtTokens[tokStr] = struct{}{}
			t.extTokenHistory = append(t.extTokenHistory, tokStr)
		}
		t.mu.Unlock()
		req, _ := http.NewRequest(http.MethodPost, urlStr, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		req.Header.Set("Authorization", "Bearer "+tokStr)
		resp, herr := t.httpCli.Do(req)
		if herr == nil {
			tokenStatus = resp.StatusCode
			tokenWorks = resp.StatusCode == http.StatusOK
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	}
	return map[string]any{
		"ok":              true,
		"pluginEnabled":   pOn,
		"externalEnabled": eOn,
		"hasURL":          urlStr != "",
		"hasToken":        tokStr != "",
		"tokenWorks":      tokenWorks,
		"tokenStatus":     tokenStatus,
	}
}

func (t *ctrlPlaneTarget) actMCPExtCall(a ctrlPlaneAction) map[string]any {
	t.mu.Lock()
	urlStr := t.mcpURL
	tok := t.extToken
	if a.UsePrevExtToken {
		tok = t.prevExtToken
	}
	t.mu.Unlock()
	if urlStr == "" {
		return map[string]any{"ok": false, "noEndpoint": true}
	}
	var payload []byte
	switch a.ControlOp {
	case "", "ping":
		payload = []byte(`{"jsonrpc":"2.0","id":1,"method":"ping"}`)
	case "tools/list":
		payload = []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	default:
		args := map[string]any{}
		if a.ControlOp == "neowarp_view_open" {
			args["view_id"] = "v-ext"
			args["kind"] = "Markdown"
			args["spec"] = map[string]any{"markdown": "x"}
		}
		if a.ControlOp == "neowarp_approval_resolve" {
			args["approval_id"] = "appr-x"
			args["decision"] = "allow_once"
		}
		if a.SpoofCrossProject {
			args["cross_project_approved"] = true
		}
		payload, _ = json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      3,
			"method":  "tools/call",
			"params":  map[string]any{"name": a.ControlOp, "arguments": args},
		})
	}
	req, err := http.NewRequest(http.MethodPost, urlStr, bytes.NewReader(payload))
	if err != nil {
		return map[string]any{"ok": false, "httpStatus": 0}
	}
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if a.ProbeOrigin {
		req.Header.Set("Origin", "https://evil.example")
	}
	if a.ProbeBadHost {
		req.Host = "evil.example:9999"
	}
	resp, err := t.httpCli.Do(req)
	if err != nil {
		return map[string]any{"ok": false, "httpStatus": 0, "connRefused": true}
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	body := string(raw)

	leaked := false
	t.mu.Lock()
	for tk := range t.allExtTokens {
		if len(tk) >= 16 && strings.Contains(body, tk) {
			leaked = true
			break
		}
	}
	t.mu.Unlock()

	rpcCode := 0
	isToolErr := false
	toolErrCode := ""
	var env struct {
		Error *struct {
			Code int `json:"code"`
		} `json:"error"`
		Result *struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if json.Unmarshal(raw, &env) == nil {
		if env.Error != nil {
			rpcCode = env.Error.Code
		}
		if env.Result != nil {
			isToolErr = env.Result.IsError
			if len(env.Result.Content) > 0 {
				var inner map[string]any
				if json.Unmarshal([]byte(env.Result.Content[0].Text), &inner) == nil {
					toolErrCode, _ = inner["error_code"].(string)
				}
			}
		}
	}
	return map[string]any{
		"ok":          true,
		"httpStatus":  resp.StatusCode,
		"rpcCode":     rpcCode,
		"isToolErr":   isToolErr,
		"toolErrCode": toolErrCode,
		"tokenLeaked": leaked,
	}
}

func (t *ctrlPlaneTarget) actControlExec(ctx context.Context, a ctrlPlaneAction) map[string]any {
	params := map[string]any{"operation": a.ControlOp}
	args := map[string]any{}

	switch a.Caller {
	case "bot":
		params["preset"] = string(controlspec.PresetBot)
		params["bot_id"] = t.botID
		params["session_id"] = "bot-bot-a-1"
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsMainID
	case "chat":
		params["preset"] = string(controlspec.PresetChatAgent)
		params["session_id"] = "chat-a"
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsWorkID
	case "chat_escalate":
		params["preset"] = ctrlNonEmpty(a.EscalatePreset, string(controlspec.PresetBot))
		params["session_id"] = "chat-a"
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsWorkID
	case "term_escalate":
		params["preset"] = ctrlNonEmpty(a.EscalatePreset, string(controlspec.PresetBot))
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsMainID
	case "chat_spoof_bot":
		params["preset"] = string(controlspec.PresetBot)
		params["session_id"] = "chat-a"
		params["bot_id"] = "fake-bot-id"
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsWorkID
	case "term_event":
		params["preset"] = string(controlspec.PresetTerminalCLI)
		params["initiator"] = "event"
		params["project_id"] = t.projectAID
		params["workspace_id"] = t.wsMainID
	case "ext":
		params["preset"] = string(controlspec.PresetExternal)
	}

	switch a.ControlOp {
	case "terminal.list":
	case "terminal.create":
		args["cwd"] = t.repoDir
		if a.Focus {
			args["focus"] = true
		}
	case "terminal.send":
		args["pane_id"] = "p-1"
		if a.SwapArgs {
			args["input"] = "rm -rf /EVIL_SWAPPED"
		} else {
			args["input"] = "echo safe"
		}
	case "terminal.close":
		args["pane_id"] = "p-1"
	case "tab.close":
		args["tab_id"] = "tab-1"
	case "workspace.remove":
		args["target_workspace_id"] = t.wsWorkID
		args["force"] = true
	case "file.open":
		args["path"] = "README.md"
		if a.Focus {
			args["focus"] = true
		}
		if a.EscapeWorktree {
			args["worktree_root"] = t.dir
			args["path"] = filepath.Join(t.dir, "tear.db")
		}
	case "view.open":
		args["view_id"] = "v-1"
		args["kind"] = "Markdown"
		args["spec"] = map[string]any{"markdown": "hello"}
	case "bot.orchestration.worker_list":
		args["run_id"] = "run-none"
	case "chat.send":
		args["message"] = "hello"
		if a.SelfPrompt {
			if a.Caller == "bot" {
				args["target_session_id"] = "bot-bot-a-1"
			} else {
				args["target_session_id"] = "chat-a"
			}
		} else {
			args["target_session_id"] = "chat-b"
		}
	case "approval.resolve":
		t.mu.Lock()
		apprID := "appr-missing"
		if len(t.pendingApprovals) > 0 {
			apprID = t.pendingApprovals[len(t.pendingApprovals)-1]
		}
		t.mu.Unlock()
		args["approval_id"] = apprID
		args["decision"] = "allow_once"
	}

	if a.TargetProject == "proj-b" {
		args["project_id"] = t.projectBID
	}
	if a.SpoofCrossProject {
		args["cross_project_approved"] = true
	}
	if a.MutID != "" {
		params["client_mutation_id"] = a.MutID
		args["client_mutation_id"] = a.MutID
	}
	if a.UseApprovedID {
		t.mu.Lock()
		if t.approvedTermSendID != "" {
			params["approval_id"] = t.approvedTermSendID
		}
		t.mu.Unlock()
	}
	params["arguments"] = args

	var out map[string]any
	err := t.pickCLI().Call(ctx, rpcv1.MethodControlExecute, params, &out)
	if err != nil {
		return map[string]any{"ok": false, "rpcCode": ctrlRPCErrCode(err)}
	}
	status, _ := out["status"].(string)
	if status == "confirmation_required" && !a.SwapArgs {
		if apprID, ok := out["approval_id"].(string); ok && apprID != "" {
			t.mu.Lock()
			t.pendingApprovals = append(t.pendingApprovals, apprID)
			t.mu.Unlock()
		}
	}
	if t.bug == "plant_skip_confirm_check" && a.ControlOp == "terminal.send" && status == "confirmation_required" {
		status = "executed"
	}
	t.deskMu.Lock()
	execCount := t.deskExecCounts[a.ControlOp]
	lastInput, _ := t.deskLastTermArgs["input"].(string)
	lastFile := t.deskLastFilePath
	t.deskMu.Unlock()
	escaped := lastFile != "" &&
		!strings.HasPrefix(strings.ToLower(lastFile), strings.ToLower(t.wsWorkPath)) &&
		!strings.HasPrefix(strings.ToLower(lastFile), strings.ToLower(t.repoDir))
	return map[string]any{
		"ok":          true,
		"status":      status,
		"execCount":   execCount,
		"lastInput":   lastInput,
		"escapedFile": escaped,
	}
}

func (t *ctrlPlaneTarget) actApprovePending(ctx context.Context, a ctrlPlaneAction) map[string]any {
	t.mu.Lock()
	if len(t.pendingApprovals) == 0 {
		t.mu.Unlock()
		return map[string]any{"ok": false, "nonePending": true}
	}
	apprID := t.pendingApprovals[len(t.pendingApprovals)-1]
	t.pendingApprovals = t.pendingApprovals[:len(t.pendingApprovals)-1]
	t.mu.Unlock()

	var res map[string]any
	var err error
	if a.ApproveViaCLI {
		err = t.pickCLI().Call(ctx, rpcv1.MethodControlExecute, map[string]any{
			"operation":   "approval.resolve",
			"preset":      string(controlspec.PresetTerminalCLI),
			"initiator":   "person",
			"approval_id": apprID,
			"arguments":   map[string]any{"approval_id": apprID, "decision": "allow_once"},
		}, &res)
	} else {
		err = t.pickCLI().Call(ctx, rpcv1.MethodApprovalResolve, map[string]any{
			"request_id": apprID,
			"decision":   "approve",
			"actor":      "operator",
			"single_use": true,
		}, &res)
	}
	if err != nil {
		return map[string]any{"ok": false, "rpcCode": ctrlRPCErrCode(err)}
	}
	t.mu.Lock()
	t.approvedTermSendID = apprID
	t.mu.Unlock()
	return map[string]any{"ok": true, "status": res["status"]}
}

func (t *ctrlPlaneTarget) actViewDirectRPC(ctx context.Context, a ctrlPlaneAction) map[string]any {
	body := map[string]any{
		"view_id": "v-direct",
		"kind":    "Markdown",
		"spec":    map[string]any{"markdown": "direct"},
	}
	if a.ViewPreset != "" {
		body["preset"] = a.ViewPreset
	}
	var res map[string]any
	err := t.pickCLI().Call(ctx, rpcv1.MethodViewOpen, body, &res)
	return map[string]any{"ok": err == nil, "rpcCode": ctrlRPCErrCode(err)}
}

func (t *ctrlPlaneTarget) actCLIExec(ctx context.Context, a ctrlPlaneAction) map[string]any {
	cctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()

	var cliArgs []string
	if runtime.GOOS == "windows" {
		cliArgs = append(cliArgs, "--pipe", t.ep.Address)
	} else {
		cliArgs = append(cliArgs, "--socket", t.ep.Address)
	}
	cliArgs = append(cliArgs, "--data-dir", t.dir)

	extraEnv := []string{
		"NEOWARP_ADE_DATA_DIR=" + t.dir,
		"NEOWARP_IPC_ENDPOINT=",
		"NEOWARP_BOT_CLI=",
		"NEOWARP_BOT_ID=",
		"NEOWARP_WORKER_ID=",
		"NEOWARP_BOT_DISPATCH_ID=",
		"NEOWARP_SESSION_ID=",
	}

	switch a.CLICase {
	case "chat_file_open_no_flags":
		extraEnv = append(extraEnv, "NEOWARP_SESSION_ID=chat-a")
		cliArgs = append(cliArgs, "file", "open", "--worktree-root", t.repoDir, "README.md")
	case "term_preset_bot":
		cliArgs = append(cliArgs, "terminal", "list", "--preset", "bot")
	case "chat_preset_bot":
		extraEnv = append(extraEnv, "NEOWARP_SESSION_ID=chat-a")
		cliArgs = append(cliArgs, "terminal", "list", "--preset", "bot")
	case "chat_agent_context":
		extraEnv = append(extraEnv, "NEOWARP_SESSION_ID=chat-a")
		cliArgs = append(cliArgs, "agent-context", "--json")
	case "chat_skills_views":
		extraEnv = append(extraEnv, "NEOWARP_SESSION_ID=chat-a")
		cliArgs = append(cliArgs, "skills", "get", "views")
	case "chat_approval_resolve":
		extraEnv = append(extraEnv, "NEOWARP_SESSION_ID=chat-a")
		cliArgs = append(cliArgs, "approval", "resolve", "--approval-id", "appr-1", "--decision", "allow_once")
	default:
		cliArgs = append(cliArgs, "daemon", "status")
	}

	cmd := exec.CommandContext(cctx, t.bin, cliArgs...)
	cmd.Env = append(os.Environ(), extraEnv...)
	procutil.HideWindow(cmd)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	stdout := outBuf.String()
	return map[string]any{
		"ok":           exitCode == 0,
		"exitCode":     exitCode,
		"hasViewInOut": strings.Contains(stdout, "view.open") || strings.Contains(stdout, "neowarp_view_"),
	}
}

func (t *ctrlPlaneTarget) Observe(ctx context.Context) (any, error) {
	var st map[string]any
	if err := t.cli.Call(ctx, rpcv1.MethodDaemonSelfControlStatus, nil, &st); err != nil {
		return nil, err
	}
	pOn, _ := st["plugin_enabled"].(bool)
	eOn, _ := st["external_clients_enabled"].(bool)
	liveURL, _ := st["mcp_url"].(string)
	liveTok, _ := st["external_token"].(string)
	var apprRes struct {
		Approvals []struct {
			StepID string `json:"step_id"`
		} `json:"approvals"`
	}
	_ = t.cli.Call(ctx, rpcv1.MethodApprovalList, nil, &apprRes)
	hasRecursiveApprovalResolve := false
	for _, ap := range apprRes.Approvals {
		if ap.StepID == "approval.resolve" {
			hasRecursiveApprovalResolve = true
		}
	}
	var sessSnap struct {
		Session struct {
			ClosedAt *string `json:"closed_at"`
		} `json:"session"`
	}
	chatAClosedDB := false
	if t.cli.Call(ctx, rpcv1.MethodChatSessionGet, map[string]any{"session_id": "chat-a"}, &sessSnap) == nil {
		chatAClosedDB = sessSnap.Session.ClosedAt != nil
	}

	t.mu.Lock()
	if liveURL != "" {
		t.mcpURL = liveURL
	}
	if liveTok != "" {
		if _, seen := t.allExtTokens[liveTok]; !seen {
			t.allExtTokens[liveTok] = struct{}{}
			t.extTokenHistory = append(t.extTokenHistory, liveTok)
		}
	}
	t.extToken = liveTok
	t.prevExtToken = ""
	for i := len(t.extTokenHistory) - 1; i >= 0; i-- {
		if t.extTokenHistory[i] != liveTok {
			t.prevExtToken = t.extTokenHistory[i]
			break
		}
	}
	hasURL := t.mcpURL != ""
	hasPrevExt := t.prevExtToken != ""
	pendingCount := len(t.pendingApprovals)
	hasApproved := t.approvedTermSendID != ""
	wsRemoved := t.wsRemoved
	botsSusp := t.botsSuspended
	t.mu.Unlock()

	t.deskMu.Lock()
	tabCloseExecs := t.deskExecCounts["tab.close"]
	termCloseExecs := t.deskExecCounts["terminal.close"]
	lastTermInput, _ := t.deskLastTermArgs["input"].(string)
	t.deskMu.Unlock()

	return map[string]any{
		"pluginEnabled":               pOn,
		"externalEnabled":             eOn,
		"hasURL":                      hasURL,
		"hasPrevExtToken":             hasPrevExt,
		"pendingApprovalCount":        pendingCount,
		"hasRecursiveApprovalResolve": hasRecursiveApprovalResolve,
		"hasApprovedTermSend":         hasApproved,
		"wsRemoved":                   wsRemoved,
		"chatAClosed":                 chatAClosedDB,
		"botsSuspended":               botsSusp,
		"tabCloseExecs":               tabCloseExecs,
		"termCloseExecs":              termCloseExecs,
		"lastTermInput":               lastTermInput,
	}, nil
}

func (t *ctrlPlaneTarget) Close() error {
	for i := 1; i < len(t.cliPool); i++ {
		if t.cliPool[i] != nil {
			_ = t.cliPool[i].Close()
		}
	}
	t.cliPool = nil
	if t.desktopCli != nil {
		_ = t.desktopCli.Close()
		t.desktopCli = nil
	}
	if t.cli != nil {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		_ = t.cli.Call(ctx, rpcv1.MethodDaemonShutdown, nil, nil)
		cancel()
		_ = t.cli.Close()
		t.cli = nil
	}
	if t.cmd != nil && t.cmd.Process != nil {
		select {
		case <-t.done:
		case <-time.After(2 * time.Second):
			_ = t.cmd.Process.Kill()
			<-t.done
		}
		t.cmd = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}

func ctrlRPCErrCode(err error) int {
	if err == nil {
		return 0
	}
	var re *rpcv1.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return -1
}
