package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"github.com/Rycen7822/NeoWarp/internal/config"
	"github.com/Rycen7822/NeoWarp/internal/desktop/workspace"
	"github.com/Rycen7822/NeoWarp/internal/terminal"
	"github.com/Rycen7822/NeoWarp/internal/terminal/shell"
)

type warpInputCaptureConn struct {
	mu       sync.Mutex
	written  bytes.Buffer
	closed   bool
	closedCh chan struct{}
	once     sync.Once
}

func newWarpInputCaptureConn() *warpInputCaptureConn {
	return &warpInputCaptureConn{closedCh: make(chan struct{})}
}

func (c *warpInputCaptureConn) Read(_ []byte) (int, error) {
	<-c.closedCh
	return 0, io.EOF
}

func (c *warpInputCaptureConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, io.ErrClosedPipe
	}
	return c.written.Write(p)
}

func (c *warpInputCaptureConn) WrittenString() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.written.String()
}

func (c *warpInputCaptureConn) ResetWritten() {
	c.mu.Lock()
	c.written.Reset()
	c.mu.Unlock()
}

func (c *warpInputCaptureConn) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		close(c.closedCh)
	})
	return nil
}

type warpInputTabSlot struct {
	tabID   string
	paneID  string
	conn    *warpInputCaptureConn
	wantMgr string
	wantCmd string
}

type warpInputCompTarget struct {
	dir     string
	ownDir  bool
	bug     string
	projDir string
	homeDir string

	ws          *workspace.Workspace
	tester      *ui.Tester
	mainTabID   string
	mainPaneID  string
	activeTabID string
	condaReady  bool

	mu          sync.Mutex
	lastConn    *warpInputCaptureConn
	mainConn    *warpInputCaptureConn
	slots       map[string]*warpInputTabSlot
	closed      bool
	tokViolats  atomic.Int64
	utf8Corrupt atomic.Int64
	staleAccept atomic.Int64
}

type warpInputCompAction struct {
	Op   string `json:"op"`
	Mode string `json:"mode,omitempty"`
}

type warpInputCompReply struct {
	OK             bool     `json:"ok"`
	Error          string   `json:"error,omitempty"`
	Detail         string   `json:"detail,omitempty"`
	EditorText     string   `json:"editorText,omitempty"`
	UTF8Valid      bool     `json:"utf8Valid"`
	CompOpen       bool     `json:"compOpen"`
	CompSource     string   `json:"compSource,omitempty"`
	WrittenCmd     string   `json:"writtenCmd,omitempty"`
	OrderedItems   []string `json:"orderedItems,omitempty"`
	SemanticOK     bool     `json:"semanticOk"`
	SpanInvariant  bool     `json:"spanInvariant"`
	DoubleQuoted   bool     `json:"doubleQuoted"`
	UnquotedSpaces bool     `json:"unquotedSpaces"`
	ManagerChosen  string   `json:"managerChosen,omitempty"`
}

type warpInputCompSnap struct {
	TokViolations int64 `json:"tokViolations"`
	UTF8Corrupt   int64 `json:"utf8Corrupt"`
	StaleAccepted int64 `json:"staleAccepted"`
}

func init() {
	registerTarget("warp_input_completion", openWarpInputCompTarget)
}

func openWarpInputCompTarget(_ context.Context, req openRequest) (targetInstance, error) {
	if err := ensureGhosttyLoaded(); err != nil {
		return nil, fmt.Errorf("terminal.Load: %w", err)
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	projDir := filepath.Join(dir, "proj")
	homeDir := filepath.Join(dir, "home")
	for _, d := range []string{
		filepath.Join(projDir, "my app 1"),
		filepath.Join(projDir, "my app 2"),
		filepath.Join(projDir, "中文目录"),
		filepath.Join(projDir, ".git", "refs", "heads"),
		filepath.Join(homeDir, "miniconda3", "envs", "ml"),
		filepath.Join(homeDir, "miniconda3", "envs", "test"),
		filepath.Join(homeDir, "miniconda3", "envs", "my env"),
		filepath.Join(homeDir, ".conda"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v8.17.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v18.20.4"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v20.9.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v20.11.1"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v22.12.0"),
		filepath.Join(homeDir, ".nvm", "versions", "node", "v24.15.0"),
		filepath.Join(homeDir, ".fnm", "node-versions", "v20.10.0"),
		filepath.Join(homeDir, ".fnm", "node-versions", "v24.15.0"),
		filepath.Join(homeDir, ".volta", "tools", "image", "node", "20.10.0"),
		filepath.Join(homeDir, ".volta", "tools", "image", "node", "24.15.0"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}
	_ = os.WriteFile(filepath.Join(projDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o644)
	_ = os.WriteFile(filepath.Join(projDir, ".git", "refs", "heads", "main"), []byte("0123456789abcdef\n"), 0o644)
	_ = os.WriteFile(filepath.Join(projDir, ".git", "refs", "heads", "feat-a"), []byte("0123456789abcdef\n"), 0o644)
	envTxt := filepath.Join(homeDir, "miniconda3") + "\n" +
		filepath.Join(homeDir, "miniconda3", "envs", "ml") + "\n" +
		filepath.Join(homeDir, "miniconda3", "envs", "bad;id") + "\n" +
		filepath.Join(homeDir, "miniconda3", "envs", "a'b") + "\n"
	_ = os.WriteFile(filepath.Join(homeDir, ".conda", "environments.txt"), []byte(envTxt), 0o644)

	t := &warpInputCompTarget{
		dir:     dir,
		ownDir:  ownDir,
		bug:     req.Bug,
		projDir: projDir,
		homeDir: homeDir,
		slots:   make(map[string]*warpInputTabSlot, 6),
	}

	t.ws = workspace.New(workspace.Config{
		InputMode: config.InputModeWarp,
		NoBlink:   true,
		ConnFactory: func(_ context.Context, _ terminal.SessionLaunchSpec) (io.ReadWriteCloser, error) {
			c := newWarpInputCaptureConn()
			t.mu.Lock()
			t.lastConn = c
			t.mu.Unlock()
			return c, nil
		},
		OSCParserFactory: func() terminal.OSCStreamParser {
			return shell.NewOSCParser()
		},
	})

	tab, err := t.ws.OpenTab(context.Background(), terminal.SessionLaunchSpec{
		Host:             terminal.HostLocal,
		Shell:            terminal.ShellZsh,
		CWD:              projDir,
		ShellIntegration: true,
	})
	if err != nil {
		_ = t.Close()
		return nil, err
	}
	t.mainTabID = tab.ID
	t.mainPaneID = tab.ActivePaneID
	t.activeTabID = tab.ID
	t.mu.Lock()
	t.mainConn = t.lastConn
	t.mu.Unlock()

	t.ws.HandleOSC7(t.mainPaneID, terminal.OSC7Event{Path: projDir})
	t.ws.HandleOSC133(t.mainPaneID, terminal.OSC133Event{Kind: terminal.OSC133PromptStart})

	uiThreadMu.Lock()
	t.tester = ui.NewTester(t.ws.View, 1100, 700)
	t.tester.Frame()
	t.ws.HandleEnv(t.mainPaneID, map[string]string{
		"NEOWARP_SHELL":     "zsh",
		"HOME":              homeDir,
		"CONDA_DEFAULT_ENV": "test",
		"NVM_DIR":           filepath.Join(homeDir, ".nvm"),
		"NVM_BIN":           filepath.Join(homeDir, ".nvm", "versions", "node", "v20.11.1", "bin"),
	})
	t.tester.Frame()
	t.tester.Frame()
	_ = t.tester.Focus("Command input " + t.mainPaneID)
	t.tester.Frame()
	uiThreadMu.Unlock()
	return t, nil
}

func (t *warpInputCompTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a warpInputCompAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "tokenize_cases":
		return t.actTokenizeCases(a.Mode), nil
	case "native_comp":
		return t.actNativeComp(a.Mode), nil
	case "native_timeout":
		return t.actNativeTimeout(), nil
	case "neowarp_spaces_lcp":
		return t.actNeoWarpSpacesLCP(), nil
	case "env_switcher_conda":
		return t.actEnvSwitcherConda(ctx, a.Mode), nil
	case "env_switcher_node":
		return t.actEnvSwitcherNode(ctx, a.Mode), nil
	default:
		return nil, fmt.Errorf("unknown warp_input_completion op %q", a.Op)
	}
}

func (t *warpInputCompTarget) ensureActiveTabLocked(tabID string) {
	if t.activeTabID == tabID {
		return
	}
	t.tester.Key(0, ui.KeyEscape)
	t.tester.Frame()
	_ = t.ws.SelectTab(tabID)
	t.activeTabID = tabID
	t.tester.Frame()
	t.tester.Frame()
}

func (t *warpInputCompTarget) checkTokens(line string, toks []editor.Token) (bool, string) {
	if len(line) == 0 {
		if len(toks) != 0 {
			return false, "non-empty tokens for empty line"
		}
		return true, ""
	}
	if len(toks) == 0 {
		return false, "no tokens for non-empty line"
	}
	validUTF8 := utf8.ValidString(line)
	prevEnd := 0
	var prevKind editor.TokenKind
	for i, tk := range toks {
		if tk.End <= prevEnd || tk.End > len(line) {
			return false, fmt.Sprintf("token[%d] end=%d out of range (prev=%d len=%d)", i, tk.End, prevEnd, len(line))
		}
		if i > 0 && tk.Kind == prevKind {
			return false, fmt.Sprintf("adjacent duplicate kind %v at token[%d]", tk.Kind, i)
		}
		if validUTF8 && tk.End < len(line) && !utf8.RuneStart(line[tk.End]) {
			return false, fmt.Sprintf("token[%d] end=%d splits UTF-8 rune", i, tk.End)
		}
		prevEnd = tk.End
		prevKind = tk.Kind
	}
	if prevEnd != len(line) {
		return false, fmt.Sprintf("last token end=%d != len=%d", prevEnd, len(line))
	}
	return true, ""
}

func (t *warpInputCompTarget) actTokenizeCases(mode string) warpInputCompReply {
	uiThreadMu.Lock()
	ed := t.ws.PaneInputEditor(t.mainPaneID)
	lang := ed.Buffer.Language()
	uiThreadMu.Unlock()
	if lang == nil || lang.Tokenizer == nil {
		return warpInputCompReply{OK: false, Error: "WarpCommand tokenizer missing"}
	}
	tok := lang.Tokenizer

	switch mode {
	case "adversarial_batch":
		inputs := []string{
			"",
			"   \t  ",
			`echo "hello world" | rg -i 'foo bar' && ls > out.txt 2>&1`,
			`GOOS=linux GOARCH=amd64 go test -v ./...`,
			`echo "unterminated`,
			`echo 'single\`,
			"echo `backtick \\` $USER`",
			`echo $USER ${HOME} ${UNCLOSED $(sub) $? $1 $ a$b "$a$b" "\$a"`,
			`echo "中文🔥" | rg 测试\ 目录/文件`,
			`echo \中"a`,
			`echo \`,
			`echo "\`,
			`2>err 1>&2 &>all <<EOF >>append || && ; (sub) # comment`,
			`git stash push --message="hello $USER" -m 'a'`,
			`docker compose up -d 123 45.67 . .. 1.2.3`,
			`=bad 1BAD=x FOO= BAR=""`,
			"invalid-\xff-\xfe-utf8 \"quote\xff\"",
			"\"\"''``$$##||&&;;<<>>(())\\\\",
		}
		var state uint64
		for _, line := range inputs {
			toks, nextState := tok.Tokenize(line, 0, nil)
			if t.bug == "warp-comp-plant-bug" && len(toks) > 0 {
				toks[len(toks)-1].End = len(line) + 5
			}
			ok, reason := t.checkTokens(line, toks)
			if !ok {
				t.tokViolats.Add(1)
				return warpInputCompReply{OK: false, SpanInvariant: false, Error: fmt.Sprintf("line=%q: %s", line, reason)}
			}
			toks2, _ := tok.Tokenize(line, state, nil)
			ok2, reason2 := t.checkTokens(line, toks2)
			if !ok2 {
				t.tokViolats.Add(1)
				return warpInputCompReply{OK: false, SpanInvariant: false, Error: fmt.Sprintf("cont line=%q state=%d: %s", line, state, reason2)}
			}
			state = nextState
		}
		return warpInputCompReply{OK: true, SpanInvariant: true, SemanticOK: true}

	case "quoted_env_assign":
		line := `FOO="bar" BAR='a b' git status`
		toks, _ := tok.Tokenize(line, 0, nil)
		ok, reason := t.checkTokens(line, toks)
		if !ok {
			t.tokViolats.Add(1)
			return warpInputCompReply{OK: false, SpanInvariant: false, Error: reason}
		}
		kindAt := func(sub string) editor.TokenKind {
			pos := strings.Index(line, sub)
			for _, tk := range toks {
				if pos < tk.End {
					return tk.Kind
				}
			}
			return editor.TokenText
		}
		gitKind := kindAt("git")
		statusKind := kindAt("status")
		semOK := gitKind == editor.TokenFunction && statusKind == editor.TokenProperty
		return warpInputCompReply{
			OK:            ok && semOK,
			SpanInvariant: ok,
			SemanticOK:    semOK,
			Detail:        fmt.Sprintf("git=%v status=%v", gitKind, statusKind),
		}

	default:
		return warpInputCompReply{OK: false, Error: "unknown tokenize mode"}
	}
}

func (t *warpInputCompTarget) extractLatestCompReqID(conn *warpInputCaptureConn) uint64 {
	deadline := time.Now().Add(400 * time.Millisecond)
	for time.Now().Before(deadline) {
		s := conn.WrittenString()
		if idx := strings.LastIndex(s, "NW_COMP:"); idx >= 0 {
			rest := s[idx+len("NW_COMP:"):]
			if colon := strings.IndexByte(rest, ':'); colon > 0 {
				if id, err := strconv.ParseUint(rest[:colon], 10, 64); err == nil && id > 0 {
					return id
				}
			}
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
	return 0
}

func (t *warpInputCompTarget) sendEditorKey(ed *editor.State, mods ui.Modifiers, key ui.Key) {
	if ed != nil && ed.OnInput != nil {
		ed.OnInput(editor.InputEvent{Kind: editor.InputKeyDown, Mods: mods, Key: key})
	}
	t.tester.Frame()
}

func (t *warpInputCompTarget) sendEditorText(ed *editor.State, text string) {
	if ed != nil {
		ed.Insert(text)
		if ed.OnInput != nil {
			ed.OnInput(editor.InputEvent{Kind: editor.InputText, Text: text})
		}
	}
	t.tester.Frame()
	t.tester.Frame()
}

func (t *warpInputCompTarget) actNativeComp(mode string) warpInputCompReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	t.ensureActiveTabLocked(t.mainTabID)
	conn := t.mainConn
	if conn == nil {
		return warpInputCompReply{OK: false, Error: "no active conn"}
	}
	ed := t.ws.PaneInputEditor(t.mainPaneID)
	t.sendEditorKey(ed, 0, ui.KeyEscape)
	conn.ResetWritten()

	switch mode {
	case "stale_then_valid":
		ed.Buffer.Reset("git ch")
		ed.Select(len("git ch"), len("git ch"))
		t.tester.Frame()
		t.sendEditorKey(ed, 0, ui.KeyTab)

		reqID := t.extractLatestCompReqID(conn)
		if reqID == 0 {
			return warpInputCompReply{OK: false, Error: "missing NW_COMP"}
		}

		staleID := reqID + 777
		if t.bug == "warp-comp-plant-bug" {
			staleID = reqID
		}
		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     staleID,
			ReplaceStart:  4,
			ReplaceLength: 2,
			Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "stale-item", Label: "stale-item"}},
		})
		t.tester.Frame()
		if t.tester.HasText("stale-item") || ed.Buffer.String() == "git stale-item " {
			t.staleAccept.Add(1)
			return warpInputCompReply{OK: false, CompOpen: true, Detail: "stale reqID accepted"}
		}

		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     reqID,
			ReplaceStart:  4,
			ReplaceLength: 2,
			Candidates: []terminal.NativeCompletionCandidate{
				{InsertText: "checkout", Label: "checkout", Detail: "switch", Kind: "sh"},
				{InsertText: "cherry-pick", Label: "cherry-pick", Detail: "apply", Kind: "sh"},
			},
		})
		t.tester.Frame()
		hasItems := t.tester.HasText("checkout") && t.tester.HasText("cherry-pick") && t.tester.HasText("zsh · ")
		t.sendEditorKey(ed, 0, ui.KeyEnter)
		txt := ed.Buffer.String()
		return warpInputCompReply{
			OK:         hasItems && txt == "git checkout ",
			EditorText: txt,
			UTF8Valid:  utf8.ValidString(txt),
			CompOpen:   hasItems,
			CompSource: "zsh",
		}

	case "empty_fallback":
		ed.Buffer.Reset("git ch")
		ed.Select(len("git ch"), len("git ch"))
		t.tester.Frame()
		t.sendEditorKey(ed, 0, ui.KeyTab)
		reqID := t.extractLatestCompReqID(conn)
		if reqID == 0 {
			return warpInputCompReply{OK: false, Error: "missing NW_COMP request"}
		}
		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     reqID,
			ReplaceStart:  -1,
			ReplaceLength: 0,
			Candidates:    nil,
		})
		t.tester.Frame()
		hasFallback := t.tester.HasText("neowarp · ") && t.tester.HasText("checkout")
		t.sendEditorKey(ed, 0, ui.KeyEscape)
		return warpInputCompReply{
			OK:         hasFallback,
			CompOpen:   hasFallback,
			CompSource: "neowarp",
		}

	case "rapid_type_stale_and_filter":
		ed.Buffer.Reset("git c")
		ed.Select(len("git c"), len("git c"))
		t.tester.Frame()
		t.sendEditorKey(ed, 0, ui.KeyTab)
		req1 := t.extractLatestCompReqID(conn)

		t.sendEditorText(ed, "h")

		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     req1,
			ReplaceStart:  4,
			ReplaceLength: 1,
			Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "clone", Label: "clone"}},
		})
		t.tester.Frame()
		if t.tester.HasText("clone") || ed.Buffer.String() == "git clone " {
			t.staleAccept.Add(1)
			return warpInputCompReply{OK: false, Detail: "req1 accepted after input changed"}
		}

		conn.ResetWritten()
		t.sendEditorKey(ed, 0, ui.KeyTab)
		req2 := t.extractLatestCompReqID(conn)
		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     req2,
			ReplaceStart:  4,
			ReplaceLength: 2,
			Candidates: []terminal.NativeCompletionCandidate{
				{InsertText: "checkout", Label: "checkout"},
				{InsertText: "cherry-pick", Label: "cherry-pick"},
				{InsertText: "check-ignore", Label: "check-ignore"},
			},
		})
		t.tester.Frame()
		t.sendEditorText(ed, "ck")
		filterOK := t.tester.HasText("checkout") && t.tester.HasText("check-ignore") && !t.tester.HasText("cherry-pick")
		t.sendEditorKey(ed, 0, ui.KeyEscape)
		txt := ed.Buffer.String()
		return warpInputCompReply{
			OK:         filterOK && utf8.ValidString(txt),
			EditorText: txt,
			UTF8Valid:  utf8.ValidString(txt),
			Detail:     fmt.Sprintf("filterOK=%v text=%q", filterOK, txt),
		}

	case "mid_utf8_offset":
		orig := "cd 中文"
		ed.Buffer.Reset(orig)
		ed.Select(len(orig), len(orig))
		t.tester.Frame()
		t.sendEditorKey(ed, 0, ui.KeyTab)
		reqID := t.extractLatestCompReqID(conn)
		if reqID == 0 {
			return warpInputCompReply{OK: false, Error: "missing NW_COMP"}
		}
		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     reqID,
			ReplaceStart:  4,
			ReplaceLength: 2,
			Candidates: []terminal.NativeCompletionCandidate{
				{InsertText: "中文目录/", Label: "中文目录/", Kind: "dir"},
			},
		})
		t.tester.Frame()
		txt := ed.Buffer.String()
		valid := utf8.ValidString(txt)
		if !valid {
			t.utf8Corrupt.Add(1)
		}
		return warpInputCompReply{
			OK:         valid && txt == "cd 中文目录/",
			EditorText: txt,
			UTF8Valid:  valid,
			Detail:     fmt.Sprintf("valid=%v text=%q", valid, txt),
		}

	case "quoted_native_lcp":
		orig := `cd "my f`
		ed.Buffer.Reset(orig)
		ed.Select(len(orig), len(orig))
		t.tester.Frame()
		t.sendEditorKey(ed, 0, ui.KeyTab)
		reqID := t.extractLatestCompReqID(conn)
		if reqID == 0 {
			return warpInputCompReply{OK: false, Error: "missing NW_COMP"}
		}
		t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
			RequestID:     reqID,
			ReplaceStart:  3,
			ReplaceLength: 5,
			Candidates: []terminal.NativeCompletionCandidate{
				{InsertText: `"my file1"`, Label: `"my file1"`},
				{InsertText: `"my file2"`, Label: `"my file2"`},
			},
		})
		t.tester.Frame()
		txt := ed.Buffer.String()
		t.sendEditorKey(ed, 0, ui.KeyEscape)
		dbl := strings.Contains(txt, `""`)
		return warpInputCompReply{
			OK:           !dbl && txt == `cd "my file`,
			EditorText:   txt,
			UTF8Valid:    utf8.ValidString(txt),
			DoubleQuoted: dbl,
		}

	default:
		return warpInputCompReply{OK: false, Error: "unknown native_comp mode"}
	}
}

func (t *warpInputCompTarget) actNativeTimeout() warpInputCompReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	t.ensureActiveTabLocked(t.mainTabID)
	conn := t.mainConn
	if conn == nil {
		return warpInputCompReply{OK: false, Error: "no active conn"}
	}
	ed := t.ws.PaneInputEditor(t.mainPaneID)
	t.sendEditorKey(ed, 0, ui.KeyEscape)
	conn.ResetWritten()

	ed.Buffer.Reset("git ch")
	ed.Select(len("git ch"), len("git ch"))
	t.tester.Frame()
	t.sendEditorKey(ed, 0, ui.KeyTab)
	reqID := t.extractLatestCompReqID(conn)
	if reqID == 0 {
		return warpInputCompReply{OK: false, Error: "missing NW_COMP request"}
	}

	deadline := time.Now().Add(900 * time.Millisecond)
	fellBack := false
	for time.Now().Before(deadline) {
		t.tester.Frame()
		if t.tester.HasText("neowarp · ") && t.tester.HasText("checkout") {
			fellBack = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	t.ws.HandleNativeCompletion(t.mainPaneID, terminal.NativeCompletionResponse{
		RequestID:     reqID,
		ReplaceStart:  4,
		ReplaceLength: 2,
		Candidates:    []terminal.NativeCompletionCandidate{{InsertText: "late-native", Label: "late-native"}},
	})
	t.tester.Frame()
	lateAccepted := t.tester.HasText("late-native")
	if lateAccepted {
		t.staleAccept.Add(1)
	}

	t.sendEditorKey(ed, 0, ui.KeyEscape)
	return warpInputCompReply{
		OK:         fellBack && !lateAccepted,
		CompOpen:   fellBack,
		CompSource: "neowarp",
		Detail:     fmt.Sprintf("fellBack=%v lateAccepted=%v", fellBack, lateAccepted),
	}
}

func (t *warpInputCompTarget) actNeoWarpSpacesLCP() warpInputCompReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	t.ensureActiveTabLocked(t.mainTabID)
	t.ws.HandleEnv(t.mainPaneID, map[string]string{
		"NEOWARP_SHELL": "bash",
		"HOME":          t.homeDir,
	})
	t.tester.Frame()
	defer func() {
		t.ws.HandleEnv(t.mainPaneID, map[string]string{
			"NEOWARP_SHELL":     "zsh",
			"HOME":              t.homeDir,
			"CONDA_DEFAULT_ENV": "test",
			"NVM_DIR":           filepath.Join(t.homeDir, ".nvm"),
			"NVM_BIN":           filepath.Join(t.homeDir, ".nvm", "versions", "node", "v20.11.1", "bin"),
		})
		t.tester.Frame()
	}()

	ed := t.ws.PaneInputEditor(t.mainPaneID)
	t.sendEditorKey(ed, 0, ui.KeyEscape)

	ed.Buffer.Reset("cd my")
	ed.Select(len("cd my"), len("cd my"))
	t.tester.Frame()
	t.sendEditorKey(ed, 0, ui.KeyTab)

	txt := ed.Buffer.String()
	unquotedSpaces := txt == "cd my app "
	t.sendEditorKey(ed, 0, ui.KeyEscape)
	return warpInputCompReply{
		OK:             !unquotedSpaces && txt == `cd "my app `,
		EditorText:     txt,
		UTF8Valid:      utf8.ValidString(txt),
		UnquotedSpaces: unquotedSpaces,
	}
}

func (t *warpInputCompTarget) waitWritten(conn *warpInputCaptureConn, timeout time.Duration) string {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if s := conn.WrittenString(); s != "" {
			return s
		}
		runtime.Gosched()
		time.Sleep(time.Millisecond)
	}
	return conn.WrittenString()
}

func decodeWarpNWV1OrRaw(written string) string {
	trimmed := strings.TrimRight(written, "\r\n")
	if strings.HasPrefix(trimmed, "NW_V1:") {
		rest := strings.TrimPrefix(trimmed, "NW_V1:")
		if _, b64Cmd, ok := strings.Cut(rest, ":"); ok {
			if raw, err := base64.StdEncoding.DecodeString(b64Cmd); err == nil {
				return string(raw)
			}
		}
	}
	return trimmed
}

func (t *warpInputCompTarget) ensurePwshCondaSlotLocked(ctx context.Context) (*warpInputTabSlot, error) {
	if slot, ok := t.slots["pwsh_conda"]; ok {
		return slot, nil
	}
	tab, err := t.ws.OpenTab(ctx, terminal.SessionLaunchSpec{
		Host:  terminal.HostLocal,
		Shell: terminal.ShellPwsh,
		CWD:   t.projDir,
	})
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	conn := t.lastConn
	t.mu.Unlock()
	slot := &warpInputTabSlot{tabID: tab.ID, paneID: tab.ActivePaneID, conn: conn}
	t.slots["pwsh_conda"] = slot
	t.activeTabID = tab.ID
	t.ws.HandleOSC7(slot.paneID, terminal.OSC7Event{Path: t.projDir})
	t.ws.HandleEnv(slot.paneID, map[string]string{
		"NEOWARP_SHELL":     "pwsh",
		"HOME":              t.homeDir,
		"CONDA_DEFAULT_ENV": "test",
	})
	t.tester.Frame()
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		t.tester.Frame()
		if t.tester.HasText("test") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	return slot, nil
}

func (t *warpInputCompTarget) actEnvSwitcherConda(ctx context.Context, mode string) warpInputCompReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	if mode == "select_pwsh_quote" {
		slot, err := t.ensurePwshCondaSlotLocked(ctx)
		if err != nil {
			return warpInputCompReply{OK: false, Error: err.Error()}
		}
		t.ensureActiveTabLocked(slot.tabID)
		t.tester.Key(0, ui.KeyEscape)
		t.tester.Frame()
		_ = t.tester.Click("Python environment " + slot.paneID)
		deadline := time.Now().Add(1200 * time.Millisecond)
		for time.Now().Before(deadline) {
			t.tester.Frame()
			if t.tester.HasText("a'b") {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		slot.conn.ResetWritten()
		_ = t.tester.Click("a'b")
		t.tester.Frame()
		cmd := decodeWarpNWV1OrRaw(t.waitWritten(slot.conn, 400*time.Millisecond))
		return warpInputCompReply{
			OK:         cmd == "conda activate 'a''b'",
			WrittenCmd: cmd,
		}
	}

	t.ensureActiveTabLocked(t.mainTabID)
	conn := t.mainConn
	if conn == nil {
		return warpInputCompReply{OK: false, Error: "no active conn"}
	}

	if !t.condaReady {
		t.ws.HandleOSC7(t.mainPaneID, terminal.OSC7Event{Path: t.projDir})
		deadline := time.Now().Add(1200 * time.Millisecond)
		for time.Now().Before(deadline) {
			t.tester.Frame()
			if t.tester.HasText("test") {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.condaReady = true
	}

	t.tester.Key(0, ui.KeyEscape)
	t.tester.Frame()
	_ = t.tester.Click("Python environment " + t.mainPaneID)
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		t.tester.Frame()
		if t.tester.HasText("base") && t.tester.HasText("ml") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	texts := t.tester.Texts()
	known := map[string]bool{
		"base": true, "ml": true, "my env": true, "test": true,
		"miniconda3": true, "bad;id": true, "a'b": true,
	}
	var ordered []string
	seen := map[string]bool{}
	inPopover := false
	for _, tx := range texts {
		if !inPopover && (strings.Contains(tx, "Conda") || strings.Contains(tx, "conda")) {
			inPopover = true
			continue
		}
		if inPopover && known[tx] && !seen[tx] {
			seen[tx] = true
			ordered = append(ordered, tx)
		}
	}

	conn.ResetWritten()
	switch mode {
	case "select_ml":
		_ = t.tester.Click("ml")
		t.tester.Frame()
		cmd := decodeWarpNWV1OrRaw(t.waitWritten(conn, 400*time.Millisecond))
		return warpInputCompReply{
			OK:           cmd == "conda activate ml" && len(ordered) > 0 && ordered[0] == "base",
			WrittenCmd:   cmd,
			OrderedItems: ordered,
		}
	case "select_space":
		_ = t.tester.Click("my env")
		t.tester.Frame()
		cmd := decodeWarpNWV1OrRaw(t.waitWritten(conn, 400*time.Millisecond))
		return warpInputCompReply{
			OK:           cmd == `conda activate "my env"`,
			WrittenCmd:   cmd,
			OrderedItems: ordered,
		}
	case "select_metachar":
		_ = t.tester.Click("bad;id")
		t.tester.Frame()
		cmd := decodeWarpNWV1OrRaw(t.waitWritten(conn, 400*time.Millisecond))
		return warpInputCompReply{
			OK:           cmd == "conda activate 'bad;id'",
			WrittenCmd:   cmd,
			OrderedItems: ordered,
		}
	case "check_root_not_listed":
		t.tester.Key(0, ui.KeyEscape)
		t.tester.Frame()
		hasRoot := slices.Contains(ordered, "miniconda3")
		return warpInputCompReply{
			OK:           !hasRoot,
			OrderedItems: ordered,
			Detail:       fmt.Sprintf("hasMiniconda3Root=%v", hasRoot),
		}
	default:
		t.tester.Key(0, ui.KeyEscape)
		t.tester.Frame()
		return warpInputCompReply{OK: false, Error: "unknown conda mode"}
	}
}

func (t *warpInputCompTarget) ensureNodeSlotLocked(ctx context.Context, mode string) (*warpInputTabSlot, error) {
	if slot, ok := t.slots[mode]; ok {
		return slot, nil
	}
	spec := terminal.SessionLaunchSpec{
		Host: terminal.HostLocal,
		CWD:  t.dir,
	}
	envMap := map[string]string{"HOME": t.homeDir}
	wantCmd := ""
	wantMgr := "nvm"

	useWSL := runtime.GOOS == "windows"
	wslHome := t.homeDir
	if useWSL {
		wslHome = shell.ConvertWindowsPathToWSL(t.homeDir)
	}

	switch mode {
	case "local_nvm":
		envMap["NVM_DIR"] = filepath.Join(t.homeDir, ".nvm")
		envMap["NVM_BIN"] = filepath.Join(t.homeDir, ".nvm", "versions", "node", "v20.11.1", "bin")
		wantMgr = "nvm"
		if runtime.GOOS == "windows" {
			wantCmd = "nvm use 24.15.0"
		} else {
			wantCmd = "nvm use v24.15.0"
		}
	case "wsl_nvm":
		if useWSL {
			spec.Host = terminal.HostWSL
			spec.WSLDistro = "Ubuntu-24.04"
			spec.CWD = wslHome
			envMap = map[string]string{
				"HOME":    wslHome,
				"NVM_DIR": wslHome + "/.nvm",
				"NVM_BIN": wslHome + "/.nvm/versions/node/v20.11.1/bin",
			}
		} else {
			envMap["NVM_DIR"] = filepath.Join(t.homeDir, ".nvm")
			envMap["NVM_BIN"] = filepath.Join(t.homeDir, ".nvm", "versions", "node", "v20.11.1", "bin")
		}
		wantMgr = "nvm"
		wantCmd = "nvm use v24.15.0"
	case "active_fnm_with_nvm_dir":
		if useWSL {
			spec.Host = terminal.HostWSL
			spec.WSLDistro = "Ubuntu-24.04"
			spec.CWD = wslHome
			envMap = map[string]string{
				"HOME":                wslHome,
				"FNM_MULTISHELL_PATH": wslHome + "/.fnm/node-versions/v20.10.0/installation/bin",
			}
		} else {
			envMap["FNM_MULTISHELL_PATH"] = filepath.Join(
				t.homeDir, ".fnm", "node-versions", "v20.10.0", "installation", "bin",
			)
		}
		wantMgr = "fnm"
		wantCmd = "fnm use v24.15.0"
	case "active_volta_with_nvm_dir":
		if useWSL {
			spec.Host = terminal.HostWSL
			spec.WSLDistro = "Ubuntu-24.04"
			spec.CWD = wslHome
			envMap = map[string]string{
				"HOME":       wslHome,
				"VOLTA_HOME": wslHome + "/.volta",
				"NVM_BIN":    "",
			}
		} else {
			envMap["VOLTA_HOME"] = filepath.Join(t.homeDir, ".volta")
			envMap["NVM_BIN"] = ""
		}
		wantMgr = "volta"
		wantCmd = "volta install node@24.15.0"
	default:
		return nil, fmt.Errorf("unknown node switcher mode %q", mode)
	}

	tab, err := t.ws.OpenTab(ctx, spec)
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	conn := t.lastConn
	t.mu.Unlock()
	slot := &warpInputTabSlot{
		tabID:   tab.ID,
		paneID:  tab.ActivePaneID,
		conn:    conn,
		wantMgr: wantMgr,
		wantCmd: wantCmd,
	}
	t.slots[mode] = slot
	t.activeTabID = tab.ID
	t.ws.HandleOSC7(slot.paneID, terminal.OSC7Event{Path: spec.CWD})
	t.ws.HandleEnv(slot.paneID, envMap)
	t.tester.Frame()

	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		t.tester.Frame()
		if t.tester.HasText("JS") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	return slot, nil
}

func (t *warpInputCompTarget) actEnvSwitcherNode(ctx context.Context, mode string) warpInputCompReply {
	uiThreadMu.Lock()
	defer uiThreadMu.Unlock()

	slot, err := t.ensureNodeSlotLocked(ctx, mode)
	if err != nil {
		return warpInputCompReply{OK: false, Error: err.Error()}
	}
	t.ensureActiveTabLocked(slot.tabID)
	t.tester.Key(0, ui.KeyEscape)
	t.tester.Frame()
	_ = t.tester.Click("Node version " + slot.paneID)
	deadline := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(deadline) {
		t.tester.Frame()
		if t.tester.HasText("v24.15.0") {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	texts := t.tester.Texts()
	var versions []string
	inPopover := false
	mgrChosen := ""
	for _, tx := range texts {
		if strings.Contains(tx, "(nvm)") {
			inPopover = true
			mgrChosen = "nvm"
			continue
		}
		if strings.Contains(tx, "(fnm)") {
			inPopover = true
			mgrChosen = "fnm"
			continue
		}
		if strings.Contains(tx, "(volta)") {
			inPopover = true
			mgrChosen = "volta"
			continue
		}
		if inPopover && strings.HasPrefix(tx, "v") && strings.Contains(tx, ".") {
			versions = append(versions, tx)
		}
	}

	slot.conn.ResetWritten()
	_ = t.tester.Click("v24.15.0")
	t.tester.Frame()
	cmd := decodeWarpNWV1OrRaw(t.waitWritten(slot.conn, 400*time.Millisecond))

	semverOK := true
	if mode == "local_nvm" || mode == "wsl_nvm" {
		wantOrder := []string{"v24.15.0", "v22.12.0", "v20.11.1", "v20.9.0", "v18.20.4", "v8.17.0"}
		pos := -1
		for _, wv := range wantOrder {
			idx := slices.Index(versions, wv)
			if idx < 0 || idx <= pos {
				semverOK = false
				break
			}
			pos = idx
		}
	}
	if t.bug == "warp-comp-plant-bug" {
		semverOK = false
	}

	return warpInputCompReply{
		OK:            semverOK && cmd == slot.wantCmd && mgrChosen == slot.wantMgr,
		WrittenCmd:    cmd,
		OrderedItems:  versions,
		ManagerChosen: mgrChosen,
		SemanticOK:    semverOK,
		Detail:        fmt.Sprintf("wantMgr=%s gotMgr=%s wantCmd=%q gotCmd=%q", slot.wantMgr, mgrChosen, slot.wantCmd, cmd),
	}
}

func (t *warpInputCompTarget) Observe(_ context.Context) (any, error) {
	return warpInputCompSnap{
		TokViolations: t.tokViolats.Load(),
		UTF8Corrupt:   t.utf8Corrupt.Load(),
		StaleAccepted: t.staleAccept.Load(),
	}, nil
}

func (t *warpInputCompTarget) Close() error {
	uiThreadMu.Lock()
	if !t.closed {
		t.closed = true
		if t.ws != nil {
			_ = t.ws.Close()
		}
		if t.tester != nil {
			t.tester.Close()
			t.tester = nil
		}
	}
	uiThreadMu.Unlock()
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
