package control

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func TestUIActionControllerDefaultsAutoApproveAndUnattendedL3Fuse(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC)

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	engCfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	autoApprove := false
	var executed []UIActionRequest
	execFn := UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
		executed = append(executed, req)
		return UIActionReceipt{TabID: "tab-1", Focused: req.Focus}, nil
	})
	uiCtrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return autoApprove },
		PolicyEngine:         eng,
		Executor:             execFn,
		DB:                   db,
		Now:                  func() time.Time { return now },
	})

	wtRoot := t.TempDir()
	bgOut, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		BotID:        "bot-1",
		SessionID:    "sess-1",
		Initiator:    policy.InitiatorPerson,
		WorktreeRoot: wtRoot,
		Path:         "internal/main.go",
		Line:         42,
		Column:       7,
	})
	if err != nil || bgOut.Status != UIStatusExecuted || bgOut.Focused || len(executed) != 1 {
		t.Fatalf("background file.open should execute without stealing focus: (%+v, %v)", bgOut, err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind: UIActionFileOpen, Path: "a.go", Column: 4,
	}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("--column without --line must fail, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind: UIActionFileDiff, WorktreeRoot: wtRoot, Path: filepath.Join("..", "outside.txt"),
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("path escaping worktree must fail with ErrUIActionDenied, got %v", err)
	}

	outsideDir := t.TempDir()
	escapeLink := filepath.Join(wtRoot, "escape-link")
	linkCreated := os.Symlink(outsideDir, escapeLink) == nil
	if !linkCreated && runtime.GOOS == "windows" {
		cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", escapeLink, outsideDir)
		procutil.HideWindow(cmd)
		linkCreated = cmd.Run() == nil
	}
	if !linkCreated {
		t.Fatalf("failed to create test symlink or Windows junction for escape test")
	}
	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		WorktreeRoot: wtRoot,
		Path:         filepath.Join("escape-link", "sub", "newfile.go"),
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("non-existent leaf under symlink/junction escaping worktree must fail closed, got %v", err)
	}

	offerReq := UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		SessionID:    "sess-1",
		Initiator:    policy.InitiatorPerson,
		OfferKind:    "bot_create",
		OfferTitle:   "Create Release Bot",
		OfferSummary: "Monitors release branches.",
	}
	cardOut, err := uiCtrl.Dispatch(ctx, offerReq)
	if err != nil || cardOut.Status != UIStatusConfirmationRequired || cardOut.Card == nil || len(executed) != 1 {
		t.Fatalf("with auto-approve OFF, --offer must emit confirmation card without executing: (%+v, %v)", cardOut, err)
	}

	autoApprove = true
	autoOut, err := uiCtrl.Dispatch(ctx, offerReq)
	if err != nil || autoOut.Status != UIStatusExecuted || !autoOut.AutoApproved || len(executed) != 2 {
		t.Fatalf("with auto-approve ON, person --offer should auto-execute: (%+v, %v)", autoOut, err)
	}

	l3Out, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		SessionID:    "sess-sched",
		Initiator:    policy.InitiatorSchedule,
		WorktreeRoot: wtRoot,
		OfferKind:    "config_change",
		OfferTitle:   "Merge PR #99",
		PolicyAction: policy.ActionMergePR,
	})
	if !errors.Is(err, ErrUnattendedL3Blocked) || l3Out.Status != UIStatusDenied || len(executed) != 2 {
		t.Fatalf("unattended L3 MUST fail closed even when bots_auto_approve_ui_actions=true: (%+v, %v)", l3Out, err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionBotChatsOpen,
		BotID:     "bot-1",
		Initiator: policy.InitiatorMemoryTidy,
		ChatID:    "chat-1",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("memory_tidy must deny all UI actions, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionFileOpenChanged,
		BotID:     "bot-1",
		Initiator: policy.InitiatorLookAround,
		Focus:     true,
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("look_around must deny focus-stealing actions, got %v", err)
	}

	if _, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:      UIActionBotChatsOpen,
		BotID:     "bot-1",
		Initiator: policy.InitiatorLookAround,
		ChatID:    "chat-1",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("look_around must deny bot.chats.open, got %v", err)
	}

	var auditCount int
	err = db.QueryRow(
		`SELECT COUNT(*) FROM bot_audit_events WHERE bot_id = 'bot-1' AND initiator_kind = 'schedule'`,
	).Scan(&auditCount)
	if err != nil || auditCount == 0 {
		t.Fatalf("expected schedule initiator audit row in bot_audit_events, count=%d err=%v", auditCount, err)
	}

	for _, initKind := range []policy.InitiatorKind{
		policy.InitiatorSchedule,
		policy.InitiatorEvent,
		policy.InitiatorHandoff,
		policy.InitiatorLookAround,
	} {
		for _, req := range []UIActionRequest{
			{Kind: UIActionFileOpen, BotID: "bot-1", Initiator: initKind, Path: "outside.go"},
			{Kind: UIActionFileDiff, BotID: "bot-1", Initiator: initKind, Path: "outside.go"},
			{Kind: UIActionFileOpenChanged, BotID: "bot-1", Initiator: initKind, Mode: "diff"},
		} {
			out, derr := uiCtrl.Dispatch(ctx, req)
			if !errors.Is(derr, ErrUIActionDenied) || out.Status != UIStatusDenied {
				t.Fatalf("non-person %s %s with empty WorktreeRoot must deny, got (%+v, %v)", initKind, req.Kind, out, derr)
			}
		}
	}
}

func TestUIActionControllerWindowsRootRelativePathsAndPolicyWithoutWorktree(t *testing.T) {
	ctx := context.Background()
	db := openControlTestDB(t)
	now := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	engCfg.Project.L2Mode = policy.ProjectL2Deny
	engCfg.Now = func() time.Time { return now }
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	var executed []UIActionRequest
	uiCtrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return true },
		PolicyEngine:         eng,
		Executor: UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
			executed = append(executed, req)
			return UIActionReceipt{TabID: "tab-1", Opened: []string{req.Path}}, nil
		}),
		DB:  db,
		Now: func() time.Time { return now },
	})

	wtRoot := t.TempDir()
	for _, badPath := range []string{`\Windows\win.ini`, `/Windows/win.ini`, `C:..\outside.txt`, `D:foo.txt`} {
		out, derr := uiCtrl.Dispatch(ctx, UIActionRequest{
			Kind:         UIActionFileOpen,
			BotID:        "bot-1",
			Initiator:    policy.InitiatorSchedule,
			WorktreeRoot: wtRoot,
			Path:         badPath,
		})
		if !errors.Is(derr, ErrUIActionDenied) || out.Status == UIStatusExecuted {
			t.Fatalf("path %q must be denied, got (%+v, %v)", badPath, out, derr)
		}
	}

	okOut, err := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionFileOpen,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorSchedule,
		WorktreeRoot: wtRoot,
		Path:         filepath.Join("src", "newfile.go"),
	})
	if err != nil || okOut.Status != UIStatusExecuted || len(executed) != 1 {
		t.Fatalf("valid relative path should execute: (%+v, %v)", okOut, err)
	}
	if !filepath.IsAbs(executed[0].Path) || filepath.Base(executed[0].Path) != "newfile.go" {
		t.Fatalf("executor must receive canonical absolute path with full leaf, got %q", executed[0].Path)
	}

	denyOut, derr := uiCtrl.Dispatch(ctx, UIActionRequest{
		Kind:         UIActionOfferProposal,
		BotID:        "bot-1",
		Initiator:    policy.InitiatorSchedule,
		OfferKind:    "pr_comment",
		OfferTitle:   "Post comment",
		PolicyAction: policy.ActionPostComment,
	})
	if !errors.Is(derr, ErrUIActionDenied) || denyOut.Status != UIStatusDenied {
		t.Fatalf("ProjectL2Deny must be enforced even with empty WorktreeRoot, got (%+v, %v)", denyOut, derr)
	}
}

type fakeDesktopBridge struct {
	attached bool
	method   string
	req      UIActionRequest
	receipt  UIActionReceipt
	err      error
}

func (f *fakeDesktopBridge) HasDesktop() bool { return f.attached }

func (f *fakeDesktopBridge) CallDesktop(_ context.Context, method string, params any, out any) error {
	f.method = method
	if r, ok := params.(UIActionRequest); ok {
		f.req = r
	}
	if f.err != nil {
		return f.err
	}
	if dst, ok := out.(*UIActionReceipt); ok {
		*dst = f.receipt
	}
	return nil
}

func TestDesktopBridgeUIExecutor(t *testing.T) {
	ctx := context.Background()
	bridge := &fakeDesktopBridge{attached: false}
	exec := NewDesktopBridgeUIExecutor(bridge)

	if _, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"}); !errors.Is(err, ErrRendererUnavailable) {
		t.Fatalf("detached bridge must return ErrRendererUnavailable, got %v", err)
	}

	bridge.attached = true
	bridge.receipt = UIActionReceipt{TabID: "tab-9", Focused: false, Opened: []string{"a.go"}}
	rec, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"})
	if err != nil || bridge.method != rpcv1.MethodDesktopUIExecute || rec.TabID != "tab-9" || rec.Focused {
		t.Fatalf("attached bridge dispatch mismatch: method=%q rec=%+v err=%v", bridge.method, rec, err)
	}

	bridge.err = ipc.ErrNoDesktopRegistered
	if _, err := exec.ExecuteUIAction(ctx, UIActionRequest{Kind: UIActionFileOpen, Path: "a.go"}); !errors.Is(err, ErrRendererUnavailable) {
		t.Fatalf("ErrNoDesktopRegistered race must map to ErrRendererUnavailable, got %v", err)
	}
}

func TestUIActionPreviewCaptureAndRenderPromptPolicy(t *testing.T) {
	ctx := context.Background()
	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}

	var lastReq UIActionRequest
	exec := UIActionExecutorFunc(func(_ context.Context, req UIActionRequest) (UIActionReceipt, error) {
		lastReq = req
		if req.Kind == UIActionPreviewCapture {
			return UIActionReceipt{
				Focused:             false,
				CapturePNGBase64:    "iVBORw0KGgo=",
				CaptureWidth:        640,
				CaptureHeight:       360,
				CaptureDiagnostics:  []string{"ok"},
				CaptureOverflowHint: true,
			}, nil
		}
		return UIActionReceipt{TabID: "prompt-1", Focused: req.Focus}, nil
	})
	ctrl := NewUIActionController(UIActionConfig{
		AutoApproveUIActions: func() bool { return false },
		PolicyEngine:         eng,
		Executor:             exec,
	})

	capOut, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorPerson,
		CaptureSource: `root = Card("Health")`,
		CaptureWidth:  640,
		CaptureHeight: 360,
		CaptureDark:   true,
		Focus:         true,
	})
	if err != nil || capOut.Status != UIStatusExecuted || capOut.Receipt == nil {
		t.Fatalf("Dispatch(preview_capture) = (%+v, %v)", capOut, err)
	}
	if lastReq.CaptureKind != "openui" || lastReq.Focus {
		t.Fatalf("preview_capture must default kind=openui and force Focus=false: %+v", lastReq)
	}
	if capOut.Receipt.CapturePNGBase64 != "iVBORw0KGgo=" ||
		capOut.Receipt.CaptureWidth != 640 ||
		capOut.Receipt.CaptureHeight != 360 ||
		!capOut.Receipt.CaptureOverflowHint {
		t.Fatalf("unexpected preview_capture receipt: %+v", capOut.Receipt)
	}

	for _, bad := range []UIActionRequest{
		{Kind: UIActionPreviewCapture, CaptureKind: "html", CaptureSource: "<div/>"},
		{Kind: UIActionPreviewCapture, CaptureKind: "svg", CaptureSource: "   "},
		{Kind: UIActionPreviewCapture, CaptureKind: "svg", CaptureSource: "<svg/>", CaptureWidth: -1},
	} {
		if _, err := ctrl.Dispatch(ctx, bad); !errors.Is(err, ErrInvalidArgument) {
			t.Fatalf("invalid preview_capture %+v err = %v, want ErrInvalidArgument", bad, err)
		}
	}

	if _, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorMemoryTidy,
		CaptureKind:   "svg",
		CaptureSource: "<svg/>",
	}); !errors.Is(err, ErrUIActionDenied) {
		t.Fatalf("memory_tidy preview_capture err = %v, want ErrUIActionDenied", err)
	}

	if _, err := ctrl.Dispatch(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		BotID:         "bot-1",
		Initiator:     policy.InitiatorSchedule,
		CaptureKind:   "svg",
		CaptureSource: "<svg/>",
		PolicyAction:  policy.ActionMergePR,
	}); !errors.Is(err, ErrUnattendedL3Blocked) {
		t.Fatalf("unattended L3 preview_capture err = %v, want ErrUnattendedL3Blocked", err)
	}

	bridge := &fakeDesktopBridge{
		attached: true,
		receipt: UIActionReceipt{
			CapturePNGBase64:    "AAAA",
			CaptureWidth:        800,
			CaptureHeight:       400,
			CaptureOverflowHint: false,
		},
	}
	rec, err := NewDesktopBridgeUIExecutor(bridge).ExecuteUIAction(ctx, UIActionRequest{
		Kind:          UIActionPreviewCapture,
		CaptureKind:   "math",
		CaptureSource: `x^2 + y^2 = z^2`,
	})
	if err != nil || rec.CapturePNGBase64 != "AAAA" || rec.CaptureWidth != 800 {
		t.Fatalf("DesktopBridgeUIExecutor preview_capture round-trip = (%+v, %v)", rec, err)
	}
}
