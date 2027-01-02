package desktop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/bots/control"
	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	chatui "github.com/Rycen7822/NeoWarp/desktop/chat"
	"github.com/Rycen7822/NeoWarp/desktop/declarative"
	"github.com/Rycen7822/NeoWarp/desktop/declarative/previewcapture"
	"github.com/Rycen7822/NeoWarp/desktop/kit"
	"github.com/Rycen7822/NeoWarp/desktop/preview"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
	"github.com/Rycen7822/NeoWarp/protocol/viewsv1"
	termcontract "github.com/Rycen7822/NeoWarp/runtime/terminal"
	"github.com/Rycen7822/NeoWarp/runtime/terminal/session"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/ui/editor"
)

func (b *DesktopBridge) handleUIExecute(ctx context.Context, raw json.RawMessage) (any, error) {
	var req control.UIActionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, invalidParams("invalid ui execute params: " + err.Error())
	}
	obj, err := decodeObj(raw, "ui execute")
	if err != nil {
		return nil, err
	}
	args, _ := decodeObj(obj.raw("args"), "ui execute args")
	kind := strings.TrimSpace(string(req.Kind))
	switch kind {
	case string(control.UIActionFileOpen):
		return b.execFileOpen(ctx, req)
	case string(control.UIActionFileDiff):
		return b.execFileDiff(ctx, req)
	case string(control.UIActionFileOpenChanged):
		return b.execFileOpenChanged(ctx, req)
	case string(control.UIActionBotChatsOpen):
		return b.execBotChatsOpen(ctx, req)
	case string(control.UIActionOfferProposal):
		return b.execOfferProposal(ctx, req)
	case string(control.UIActionPreviewCapture):
		return b.execPreviewCapture(ctx, req)
	case "tab.list":
		return b.execTabList(ctx)
	case "tab.create":
		return b.execTabCreate(ctx, req, obj, args)
	case "tab.focus":
		return b.execTabFocus(ctx, firstNonEmptyString(obj.str("tab_id"), args.str("tab_id")))
	case "tab.close":
		return b.execTabClose(ctx, firstNonEmptyString(obj.str("tab_id"), args.str("tab_id")))
	default:
		return nil, invalidParams(fmt.Sprintf("unknown ui action kind %q", kind))
	}
}

func (b *DesktopBridge) execFileOpen(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return control.UIActionReceipt{}, invalidParams("file.open requires path")
	}
	if req.Line < 0 || req.Column < 0 || (req.Column > 0 && req.Line <= 0) {
		return control.UIActionReceipt{}, invalidParams("invalid line/column")
	}
	if b.sh.wb == nil || b.sh.wb.previewState == nil {
		return control.UIActionReceipt{}, unavailableErr("preview panel unavailable")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		root := firstNonEmptyString(req.WorktreeRoot, b.sh.activeWorkspaceRoot())
		link, err := preview.ResolveLink(path, root, b.sh.wb.host, b.sh.wb.mapper)
		if err != nil {
			return control.UIActionReceipt{}, invalidParams(err.Error())
		}
		if err := b.sh.wb.previewState.OpenLink(ctx, link); err != nil {
			return control.UIActionReceipt{}, err
		}
		if req.Line > 0 {
			if ed := b.sh.wb.previewState.EditorState(); ed != nil {
				ed.GoTo(editor.Pos{Line: req.Line - 1, Col: max(req.Column-1, 0)})
				ed.ScrollTo(req.Line - 1)
			}
		}
		if req.Focus {
			b.sh.focusInspectorPane(PanePreview)
		}
		return control.UIActionReceipt{TabID: b.sh.currentActiveTabID(), Focused: req.Focus, Opened: []string{link.HostPath}}, nil
	})
}

func (b *DesktopBridge) execFileDiff(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	path := strings.TrimSpace(req.Path)
	if path == "" {
		return control.UIActionReceipt{}, invalidParams("file.diff requires path")
	}
	if b.sh.wb == nil || b.sh.wb.reviewState == nil {
		return control.UIActionReceipt{}, unavailableErr("review panel unavailable")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		root := firstNonEmptyString(req.WorktreeRoot, b.sh.activeWorkspaceRoot())
		resolved := path
		if root != "" && !filepath.IsAbs(path) {
			resolved = filepath.Join(root, path)
		}
		if root != "" {
			if strings.TrimSpace(b.sh.wb.reviewState.RepoRoot()) == "" {
				b.sh.wb.reviewState.SetRepoRoot(root)
			}
			b.sh.refreshGitAsync(root, "")
		}
		cleanPath := filepath.Clean(path)
		for _, card := range b.sh.wb.reviewState.WorktreeCards() {
			if card.Path == path || filepath.Clean(card.Path) == cleanPath {
				b.sh.wb.reviewState.SetCardExpanded(card.ID, true)
			}
		}
		if req.Focus {
			b.sh.focusInspectorPane(PaneReview)
		}
		return control.UIActionReceipt{TabID: b.sh.currentActiveTabID(), Focused: req.Focus, Opened: []string{resolved}}, nil
	})
}

func (b *DesktopBridge) execFileOpenChanged(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	if b.sh.wb == nil || b.sh.wb.reviewState == nil {
		return control.UIActionReceipt{}, unavailableErr("review panel unavailable")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		root := firstNonEmptyString(req.WorktreeRoot, b.sh.activeWorkspaceRoot())
		if root != "" {
			b.sh.refreshGitAsync(root, "")
		}
		cards := b.sh.wb.reviewState.WorktreeCards()
		opened := make([]string, 0, len(cards))
		for _, c := range cards {
			opened = append(opened, c.Path)
		}
		if req.Focus {
			b.sh.focusInspectorPane(PaneReview)
		}
		return control.UIActionReceipt{TabID: b.sh.currentActiveTabID(), Focused: req.Focus, Opened: opened}, nil
	})
}

func (b *DesktopBridge) execBotChatsOpen(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	chatID := strings.TrimSpace(req.ChatID)
	if chatID == "" {
		return control.UIActionReceipt{}, invalidParams("bot.chats.open requires chat_id")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		tabID := b.sh.OpenBotChatTab(req.BotID, chatID, "", req.Focus)
		if tabID == "" {
			return control.UIActionReceipt{}, unavailableErr("chat host unavailable")
		}
		return control.UIActionReceipt{TabID: tabID, Focused: req.Focus, Opened: []string{tabID}}, nil
	})
}

func (b *DesktopBridge) execOfferProposal(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	if strings.TrimSpace(req.OfferTitle) == "" {
		return control.UIActionReceipt{}, invalidParams("offer.proposal requires offer_title")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		if b.sh.toasts != nil {
			b.sh.toasts.Push(kit.ToastItem{Title: req.OfferTitle, Message: req.OfferSummary, Tone: kit.ToastInfo})
		}
		return control.UIActionReceipt{TabID: b.sh.currentActiveTabID()}, nil
	})
}

func (b *DesktopBridge) execPreviewCapture(ctx context.Context, req control.UIActionRequest) (control.UIActionReceipt, error) {
	kind := strings.ToLower(strings.TrimSpace(req.CaptureKind))
	if kind == "" {
		kind = "openui"
	}
	if strings.TrimSpace(req.CaptureSource) == "" {
		return control.UIActionReceipt{}, invalidParams("ui.preview_capture requires capture_source")
	}
	res, err := previewcapture.Capture(ctx, previewcapture.CaptureRequest{
		Kind:   kind,
		Source: req.CaptureSource,
		Width:  req.CaptureWidth,
		Height: req.CaptureHeight,
		Dark:   req.CaptureDark,
	})
	if err != nil {
		if errors.Is(err, previewcapture.ErrEmptySource) || errors.Is(err, previewcapture.ErrUnsupportedKind) {
			return control.UIActionReceipt{}, invalidParams(err.Error())
		}
		return control.UIActionReceipt{}, err
	}
	return control.UIActionReceipt{
		Focused:             false,
		CapturePNGBase64:    base64.StdEncoding.EncodeToString(res.PNG),
		CaptureWidth:        res.Width,
		CaptureHeight:       res.Height,
		CaptureDiagnostics:  res.Diagnostics,
		CaptureOverflowHint: res.OverflowHint,
	}, nil
}

type desktopTabInfo struct {
	TabID   string   `json:"tab_id"`
	Kind    string   `json:"kind"`
	Title   string   `json:"title"`
	CWD     string   `json:"cwd,omitempty"`
	Active  bool     `json:"active"`
	PaneIDs []string `json:"pane_ids,omitempty"`
}

func (b *DesktopBridge) execTabList(ctx context.Context) (any, error) {
	type res struct {
		Tabs        []desktopTabInfo `json:"tabs"`
		ActiveTabID string           `json:"active_tab_id"`
	}
	return postUIResult(b, ctx, func() (res, error) {
		activeID := b.sh.currentActiveTabID()
		out := res{ActiveTabID: activeID}
		if b.sh.workspace != nil {
			for _, tab := range b.sh.workspace.Tabs() {
				out.Tabs = append(out.Tabs, desktopTabInfo{
					TabID: tab.ID, Kind: "terminal", Title: tab.Title, CWD: tab.CWD,
					Active: tab.ID == activeID, PaneIDs: collectPaneIDs(tab.Root),
				})
			}
		}
		if b.sh.chatTabs != nil {
			for _, c := range b.sh.chatTabs.Peek() {
				out.Tabs = append(out.Tabs, desktopTabInfo{TabID: c.ID, Kind: "chat", Title: c.Title, CWD: c.WorkspaceDir, Active: c.ID == activeID})
			}
		}
		if b.sh.blankTabs != nil {
			for _, bl := range b.sh.blankTabs.Peek() {
				out.Tabs = append(out.Tabs, desktopTabInfo{TabID: bl.ID, Kind: "blank", Title: bl.Title, CWD: bl.WorkspaceDir, Active: bl.ID == activeID})
			}
		}
		if b.sh.FactoryTabOpen() {
			out.Tabs = append(out.Tabs, desktopTabInfo{
				TabID:  factoryTabID,
				Kind:   "factory",
				Title:  b.sh.factoryTabTitle(),
				Active: factoryTabID == activeID,
			})
		}
		return out, nil
	})
}

func (b *DesktopBridge) execTabCreate(
	ctx context.Context, req control.UIActionRequest, obj, args rawObj,
) (control.UIActionReceipt, error) {
	tabKind := strings.ToLower(firstNonEmptyString(obj.str("tab_kind"), args.str("kind"), "terminal"))
	if tabKind != "terminal" && tabKind != "chat" && tabKind != "file" {
		return control.UIActionReceipt{}, invalidParams(fmt.Sprintf("unsupported tab kind %q", tabKind))
	}
	title := firstNonEmptyString(obj.str("title"), args.str("title"))
	cwd := firstNonEmptyString(obj.str("cwd"), args.str("cwd"))
	focus := req.Focus || args.boolean("focus")
	filePath := firstNonEmptyString(req.Path, args.str("path"))

	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		switch tabKind {
		case "terminal":
			tab, err := b.sh.openManagedTerminalTab(ctx, cwd, "", title, focus)
			if err != nil {
				return control.UIActionReceipt{}, err
			}
			return control.UIActionReceipt{TabID: tab.ID, Focused: focus, Opened: []string{tab.ID}}, nil
		case "chat":
			tabID := b.sh.openManagedChatTab(title, focus)
			if tabID == "" {
				return control.UIActionReceipt{}, unavailableErr("chat host unavailable")
			}
			return control.UIActionReceipt{TabID: tabID, Focused: focus, Opened: []string{tabID}}, nil
		default:
			if filePath != "" {
				if err := b.sh.OpenBotFilePreview(filePath, focus); err != nil {
					return control.UIActionReceipt{}, err
				}
				return control.UIActionReceipt{TabID: b.sh.currentActiveTabID(), Focused: focus, Opened: []string{filePath}}, nil
			}
			tabID := b.sh.openManagedBlankTab(title, focus)
			return control.UIActionReceipt{TabID: tabID, Focused: focus, Opened: []string{tabID}}, nil
		}
	})
}

func (b *DesktopBridge) execTabFocus(ctx context.Context, tabID string) (control.UIActionReceipt, error) {
	if tabID == "" {
		return control.UIActionReceipt{}, invalidParams("tab.focus requires tab_id")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		if !b.sh.jumpToTab(tabID) {
			return control.UIActionReceipt{}, notFoundErr("tab %q not found", tabID)
		}
		return control.UIActionReceipt{TabID: tabID, Focused: true}, nil
	})
}

func (b *DesktopBridge) execTabClose(ctx context.Context, tabID string) (control.UIActionReceipt, error) {
	if tabID == "" {
		return control.UIActionReceipt{}, invalidParams("tab.close requires tab_id")
	}
	return postUIResult(b, ctx, func() (control.UIActionReceipt, error) {
		switch {
		case tabID == factoryTabID:
			if !b.sh.FactoryTabOpen() {
				return control.UIActionReceipt{}, notFoundErr("factory tab %q not found", tabID)
			}
			b.sh.CloseFactoryPane()
		case strings.HasPrefix(tabID, chatTabPrefix):
			if !b.sh.CloseChatTab(tabID) {
				return control.UIActionReceipt{}, notFoundErr("chat tab %q not found", tabID)
			}
		case strings.HasPrefix(tabID, blankTabPrefix):
			if !b.sh.CloseBlankTab(tabID) {
				return control.UIActionReceipt{}, notFoundErr("blank tab %q not found", tabID)
			}
		default:
			if err := b.sh.CloseTab(tabID); err != nil {
				if errors.Is(err, session.ErrTabNotFound) {
					return control.UIActionReceipt{}, notFoundErr("%s", err.Error())
				}
				return control.UIActionReceipt{}, err
			}
		}
		return control.UIActionReceipt{TabID: tabID}, nil
	})
}

func (b *DesktopBridge) handleTerminalOp(ctx context.Context, raw json.RawMessage) (any, error) {
	env, err := decodeObj(raw, "terminal op")
	if err != nil {
		return nil, err
	}
	if b.sh.workspace == nil {
		return nil, unavailableErr("terminal workspace unavailable")
	}
	args, err := decodeObj(env.raw("args", "params"), "terminal op args")
	if err != nil {
		return nil, err
	}
	switch op := env.str("op"); op {
	case "terminal.list":
		return b.execTerminalList(ctx, args)
	case "terminal.create":
		return b.execTerminalCreate(ctx, args)
	case "terminal.split":
		return b.execTerminalSplit(ctx, args)
	case "terminal.send":
		return b.execTerminalSend(ctx, args)
	case "terminal.read":
		return b.execTerminalRead(ctx, args)
	case "terminal.wait":
		return b.execTerminalWait(ctx, args)
	case "terminal.close":
		return b.execTerminalClose(ctx, args)
	default:
		return nil, invalidParams(fmt.Sprintf("unknown terminal op %q", op))
	}
}

type desktopTerminalPaneInfo struct {
	PaneID      string `json:"pane_id"`
	TabID       string `json:"tab_id"`
	Title       string `json:"title"`
	CWD         string `json:"cwd,omitempty"`
	Active      bool   `json:"active"`
	HasTerminal bool   `json:"has_terminal"`
}

func (b *DesktopBridge) resolveTerminalPane(ctx context.Context, op string, args rawObj) (string, *terminal.Terminal, error) {
	paneID := args.str("pane_id")
	if paneID == "" {
		return "", nil, invalidParams(op + " requires pane_id")
	}
	term, err := postUIResult(b, ctx, func() (*terminal.Terminal, error) {
		t := b.sh.workspace.TerminalForPane(paneID)
		if t == nil {
			return nil, notFoundErr("terminal pane %q not found", paneID)
		}
		return t, nil
	})
	return paneID, term, err
}

func (b *DesktopBridge) execTerminalList(ctx context.Context, args rawObj) (any, error) {
	tabFilter := args.str("tab_id")
	type res struct {
		Panes        []desktopTerminalPaneInfo `json:"panes"`
		ActivePaneID string                    `json:"active_pane_id"`
		ActiveTabID  string                    `json:"active_tab_id"`
	}
	return postUIResult(b, ctx, func() (res, error) {
		activePane, activeTab := b.sh.workspace.ActivePaneID(), b.sh.workspace.ActiveTabID()
		out := res{ActivePaneID: activePane, ActiveTabID: activeTab}
		for _, tab := range b.sh.workspace.Tabs() {
			if tabFilter != "" && tab.ID != tabFilter {
				continue
			}
			for _, pid := range collectPaneIDs(tab.Root) {
				out.Panes = append(out.Panes, desktopTerminalPaneInfo{
					PaneID: pid, TabID: tab.ID, Title: tab.Title,
					CWD:         firstNonEmptyString(b.sh.workspace.PaneCWD(pid), tab.CWD),
					Active:      pid == activePane && tab.ID == activeTab,
					HasTerminal: b.sh.workspace.TerminalForPane(pid) != nil,
				})
			}
		}
		return out, nil
	})
}

func (b *DesktopBridge) execTerminalCreate(ctx context.Context, args rawObj) (any, error) {
	cwd, shellName, title, focus := args.str("cwd"), args.str("shell"), args.str("title"), args.boolean("focus")
	return postUIResult(b, ctx, func() (map[string]any, error) {
		tab, err := b.sh.openManagedTerminalTab(ctx, cwd, shellName, title, focus)
		if err != nil {
			return nil, err
		}
		return map[string]any{"tab_id": tab.ID, "pane_id": tab.ActivePaneID, "cwd": tab.CWD, "focused": focus}, nil
	})
}

func (b *DesktopBridge) execTerminalSplit(ctx context.Context, args rawObj) (any, error) {
	paneID := args.str("pane_id")
	if paneID == "" {
		return nil, invalidParams("terminal.split requires pane_id")
	}
	dir := termcontract.SplitHorizontal
	switch strings.ToLower(args.str("direction")) {
	case "", "horizontal":
	case "vertical":
		dir = termcontract.SplitVertical
	default:
		return nil, invalidParams("direction must be horizontal or vertical")
	}
	cwd, focus := args.str("cwd"), args.boolean("focus")

	return postUIResult(b, ctx, func() (map[string]any, error) {
		if !b.sh.workspace.HasLivePane(paneID) {
			return nil, notFoundErr("pane %q not found", paneID)
		}
		prev := b.sh.captureFocusState()
		before := make(map[string]struct{})
		for _, tab := range b.sh.workspace.Tabs() {
			for _, pid := range collectPaneIDs(tab.Root) {
				before[pid] = struct{}{}
			}
		}
		var spec termcontract.SessionLaunchSpec
		if cwd != "" {
			spec.CWD = cwd
		}
		updated, err := b.sh.workspace.SplitPane(ctx, paneID, dir, spec)
		if err != nil {
			return nil, err
		}
		newPaneID := updated.ActivePaneID
		for _, pid := range collectPaneIDs(updated.Root) {
			if _, existed := before[pid]; !existed {
				newPaneID = pid
				break
			}
		}
		if !focus {
			if prev.paneID != "" && b.sh.workspace.HasLivePane(prev.paneID) {
				_ = b.sh.workspace.Manager().FocusPane(prev.paneID)
			}
			b.sh.restoreFocusState(prev)
		} else {
			b.sh.clearOverlaysForTerminal()
			_ = b.sh.workspace.FocusPane(newPaneID)
			b.sh.syncActiveTabMetadata()
			b.sh.focusActiveTerminal()
		}
		return map[string]any{"tab_id": updated.ID, "pane_id": newPaneID, "direction": string(dir), "focused": focus}, nil
	})
}

func (b *DesktopBridge) execTerminalSend(ctx context.Context, args rawObj) (any, error) {
	if args.str("pane_id") == "" {
		return nil, invalidParams("terminal.send requires pane_id")
	}
	input := args.rawStr("input")
	if input == "" {
		return nil, invalidParams("terminal.send requires non-empty input")
	}
	paneID, term, err := b.resolveTerminalPane(ctx, "terminal.send", args)
	if err != nil {
		return nil, err
	}
	if args.boolean("enter") && !strings.HasSuffix(input, "\r") && !strings.HasSuffix(input, "\n") {
		input += "\r"
	}
	if err := term.SendContext(ctx, []byte(input)); err != nil {
		return nil, err
	}
	return map[string]any{"pane_id": paneID, "bytes_written": len(input)}, nil
}

func (b *DesktopBridge) execTerminalRead(ctx context.Context, args rawObj) (any, error) {
	paneID, term, err := b.resolveTerminalPane(ctx, "terminal.read", args)
	if err != nil {
		return nil, err
	}
	maxLines := args.i(defaultTerminalReadMax, "lines")
	if maxLines <= 0 {
		maxLines = defaultTerminalReadMax
	}
	text, lineCount, totalLines := tailPlainText(term.Text(), min(maxLines, maxTerminalReadLines))
	return map[string]any{"pane_id": paneID, "text": text, "lines": lineCount, "total_lines": totalLines}, nil
}

func (b *DesktopBridge) execTerminalWait(ctx context.Context, args rawObj) (any, error) {
	paneID, term, err := b.resolveTerminalPane(ctx, "terminal.wait", args)
	if err != nil {
		return nil, err
	}
	pattern := args.rawStr("pattern")
	timeoutMs := args.i(defaultTerminalWaitMs, "timeout_ms")
	if timeoutMs <= 0 {
		timeoutMs = defaultTerminalWaitMs
	}
	timeoutMs = min(timeoutMs, maxTerminalWaitMs)

	var re *regexp.Regexp
	if pattern != "" {
		re, _ = regexp.Compile(pattern)
	}
	matches := func(text string) bool {
		if pattern == "" {
			ps, ok := b.sh.workspace.PanePromptState(paneID)
			return !ok || ps.Phase != session.PromptPhaseRunning
		}
		if re != nil {
			return re.MatchString(text)
		}
		return strings.Contains(text, pattern)
	}

	started := time.Now()
	reply := func(cur string, matched, timedOut, exited bool) map[string]any {
		tail, _, _ := tailPlainText(cur, defaultTerminalReadMax)
		res := map[string]any{
			"pane_id": paneID, "matched": matched, "timed_out": timedOut,
			"text": tail, "elapsed_ms": time.Since(started).Milliseconds(),
		}
		if exited {
			res["exited"] = true
		}
		return res
	}
	check := func() (map[string]any, bool) {
		if cur := term.Text(); matches(cur) {
			return reply(cur, true, false, false), true
		}
		return nil, false
	}
	if res, ok := check(); ok {
		return res, nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()

	dirtyCh := make(chan struct{}, 1)
	mirror, merr := term.NewMirrorWithCallback(func() {
		select {
		case dirtyCh <- struct{}{}:
		default:
		}
	})
	if merr == nil && mirror != nil {
		defer mirror.Close()
	}
	var fallbackCh <-chan time.Time
	if merr != nil {
		ticker := time.NewTicker(40 * time.Millisecond)
		defer ticker.Stop()
		fallbackCh = ticker.C
	}

	for {
		select {
		case <-dirtyCh:
			if res, ok := check(); ok {
				return res, nil
			}
		case <-fallbackCh:
			if res, ok := check(); ok {
				return res, nil
			}
		case <-term.Done():
			cur := term.Text()
			return reply(cur, matches(cur), false, true), nil
		case <-waitCtx.Done():
			cur := term.Text()
			return reply(cur, matches(cur), errors.Is(waitCtx.Err(), context.DeadlineExceeded), false), nil
		}
	}
}

func (b *DesktopBridge) execTerminalClose(ctx context.Context, args rawObj) (any, error) {
	paneID := args.str("pane_id")
	if paneID == "" {
		return nil, invalidParams("terminal.close requires pane_id")
	}
	return postUIResult(b, ctx, func() (map[string]any, error) {
		if !b.sh.workspace.HasLivePane(paneID) {
			return nil, notFoundErr("pane %q not found", paneID)
		}
		if err := b.sh.closeTerminalPane(paneID, false); err != nil {
			return nil, err
		}
		return map[string]any{"pane_id": paneID, "closed": true}, nil
	})
}

func (b *DesktopBridge) handleViewDispatch(ctx context.Context, raw json.RawMessage) (any, error) {
	env, err := decodeObj(raw, "view dispatch")
	if err != nil {
		return nil, err
	}
	if b.sh.wb == nil || b.sh.wb.ade == nil {
		return nil, unavailableErr("ade host unavailable")
	}
	p, err := decodeObj(env.raw("params", "args"), "view dispatch")
	if err != nil {
		return nil, err
	}
	switch op := env.str("op"); op {
	case rpcv1.MethodViewOpen:
		return b.execViewOpen(ctx, p)
	case rpcv1.MethodViewPatch:
		return b.execViewPatch(ctx, p)
	case rpcv1.MethodViewClose:
		return b.withActiveView(ctx, p, func(dh *declarative.DeclarativeHost, cur viewsv1.ViewEnvelope, targetID string) (map[string]any, error) {
			closedID := firstNonEmptyString(targetID, cur.ViewID)
			dh.CloseView(closedID)
			if !dh.Active() && b.sh.Mode() == ModeSplit && b.sh.inspector.Peek() == PaneDeclarative {
				b.sh.SetMode(ModeTerminal)
			}
			return map[string]any{"view_id": closedID, "closed": true}, nil
		})
	case rpcv1.MethodViewSnapshot:
		return b.withActiveView(ctx, p, func(dh *declarative.DeclarativeHost, cur viewsv1.ViewEnvelope, targetID string) (map[string]any, error) {
			ctrl := dh.Controller()
			if targetID != "" {
				if c := dh.ViewController(targetID); c != nil {
					ctrl = c
				}
			}
			return map[string]any{
				"active": dh.Active(), "view_id": cur.ViewID, "kind": string(cur.Kind),
				"title": cur.Title, "revision": cur.Revision, "status": string(ctrl.Status()),
				"envelope": cur, "form_values": ctrl.FormValues(),
			}, nil
		})
	case rpcv1.MethodViewAction:
		return b.execViewAction(ctx, p)
	case rpcv1.MethodViewStreamChunk:
		return b.execViewStreamChunk(ctx, p)
	default:
		return nil, invalidParams(fmt.Sprintf("unknown view op %q", op))
	}
}

var viewKindAliases = map[string]viewsv1.ViewKind{
	"tree": viewsv1.KindTree, "table": viewsv1.KindTable, "form": viewsv1.KindForm,
	"markdown": viewsv1.KindMarkdown, "diff": viewsv1.KindDiff, "editor": viewsv1.KindEditor,
	"chart": viewsv1.KindChart, "artifact": viewsv1.KindArtifact,
}

func normalizeViewKind(raw string) viewsv1.ViewKind {
	clean := strings.TrimSpace(raw)
	if k, ok := viewKindAliases[strings.ToLower(clean)]; ok {
		return k
	}
	return viewsv1.ViewKind(clean)
}

func (b *DesktopBridge) withActiveView(
	ctx context.Context, p rawObj,
	fn func(dh *declarative.DeclarativeHost, cur viewsv1.ViewEnvelope, targetID string) (map[string]any, error),
) (any, error) {
	targetID := p.str("view_id", "viewId")
	return postUIResult(b, ctx, func() (map[string]any, error) {
		dh := b.sh.wb.ade.DeclarativeHost()
		ctrl := dh.Controller()
		if targetID != "" {
			if c := dh.ViewController(targetID); c != nil {
				ctrl = c
			}
		}
		cur := ctrl.Envelope()
		if targetID != "" && cur.ViewID != "" && cur.ViewID != targetID {
			return nil, notFoundErr("view %q not active", targetID)
		}
		return fn(dh, cur, targetID)
	})
}

func (b *DesktopBridge) resolveBotChatSession(p rawObj) (*chatui.SessionState, string) {
	return b.resolveBotChatSessionByIDs(p.str("bot_id", "botId"), p.str("session_id", "sessionId"))
}

func (b *DesktopBridge) execViewOpen(ctx context.Context, p rawObj) (any, error) {
	env := viewsv1.ViewEnvelope{
		APIVersion: firstNonEmptyString(p.str("apiVersion"), viewsv1.APIVersion),
		ViewID:     p.str("viewId", "view_id"),
		Kind:       normalizeViewKind(p.str("kind")),
		Title:      p.str("title"),
		Revision:   max(p.u64("revision"), 1),
		ReadOnly:   p.boolean("readOnly", "read_only"),
		Payload:    p.raw("payload", "spec"),
	}
	if err := env.Validate(); err != nil {
		return nil, invalidParams(err.Error())
	}
	if _, err := declarative.DecodeViewSpec(env.Kind, env.Payload); err != nil {
		return nil, invalidParams(err.Error())
	}
	focus := p.boolean("focus")
	return postUIResult(b, ctx, func() (map[string]any, error) {
		dh := b.sh.wb.ade.DeclarativeHost()
		if err := dh.ApplyEnvelope(env); err != nil {
			return nil, mapDeclarativeError(err)
		}
		ctrl := dh.ViewController(env.ViewID)
		if ctrl == nil {
			ctrl = dh.Controller()
		}
		inlineAttached := false
		focused := false
		sessID := ""
		if sess, tabID := b.resolveBotChatSession(p); sess != nil {
			row := chatui.NewMessageRow("decl-"+env.ViewID, "", chatui.RoleAssistant, "", false)
			row.DeclarativeHost = dh
			row.DeclarativeViewID = env.ViewID
			row.OnExpandDeclarative = func(viewID string) {
				b.sh.ExpandDeclarativeView(viewID)
			}
			sess.AppendRow(row)
			inlineAttached = true
			sessID = sess.SessionID
			if focus && tabID != "" {
				b.sh.ActivateChatTab(tabID)
				focused = true
			}
		}
		res := map[string]any{
			"view_id": env.ViewID, "kind": string(env.Kind),
			"revision": ctrl.Envelope().Revision, "active": dh.Active(),
			"inline": inlineAttached, "focused": focused,
		}
		if sessID != "" {
			res["session_id"] = sessID
		}
		return res, nil
	})
}

func (b *DesktopBridge) execViewPatch(ctx context.Context, p rawObj) (any, error) {
	viewID := p.str("viewId", "view_id")
	if viewID == "" {
		return nil, invalidParams("view.patch requires view_id")
	}
	body := p.raw("payload", "patch")
	if len(body) == 0 {
		return nil, invalidParams("view.patch requires patch payload")
	}
	patch := viewsv1.ViewPatch{
		APIVersion: p.str("apiVersion"), ViewID: viewID, Kind: normalizeViewKind(p.str("kind")),
		BaseRevision: p.u64("baseRevision", "base_revision"), Revision: p.u64("revision"),
		Title: p.strPtr("title"), Payload: body,
	}
	return postUIResult(b, ctx, func() (map[string]any, error) {
		dh := b.sh.wb.ade.DeclarativeHost()
		ctrl := dh.ViewController(viewID)
		if ctrl == nil {
			ctrl = dh.Controller()
		}
		cur := ctrl.Envelope()
		if !patch.Kind.Valid() {
			patch.Kind = cur.Kind
		}
		if patch.APIVersion == "" {
			patch.APIVersion = viewsv1.APIVersion
		}
		if patch.BaseRevision == 0 && cur.Revision > 0 {
			patch.BaseRevision = cur.Revision
		}
		if patch.Revision == 0 {
			patch.Revision = patch.BaseRevision + 1
		}
		if err := dh.ApplyPatch(patch); err != nil {
			return nil, mapDeclarativeError(err)
		}
		return map[string]any{"view_id": patch.ViewID, "revision": ctrl.Envelope().Revision}, nil
	})
}

func (b *DesktopBridge) execViewAction(ctx context.Context, p rawObj) (any, error) {
	actionID := p.str("action_id", "actionId")
	if actionID == "" {
		return nil, invalidParams("view.action requires action_id")
	}
	viewID, rawPayload := p.str("view_id", "viewId"), p.raw("payload")
	return postUIResult(b, ctx, func() (map[string]any, error) {
		dh := b.sh.wb.ade.DeclarativeHost()
		ctrl := dh.Controller()
		if viewID != "" {
			if c := dh.ViewController(viewID); c != nil {
				ctrl = c
			}
		}
		var parsed any
		if len(rawPayload) > 0 {
			_ = json.Unmarshal(rawPayload, &parsed)
		}
		ctrl.TriggerAction(actionID, parsed)
		return map[string]any{"view_id": firstNonEmptyString(viewID, ctrl.Envelope().ViewID), "action_id": actionID, "dispatched": true}, nil
	})
}

func (b *DesktopBridge) execViewStreamChunk(ctx context.Context, p rawObj) (any, error) {
	chunk := viewsv1.StreamChunk{
		APIVersion: p.rawStr("apiVersion"),
		StreamID:   p.str("streamId", "stream_id"),
		ChunkSeq:   p.u64("chunkSeq", "chunk_seq"),
		Kind:       viewsv1.StreamKind(p.rawStr("kind")),
		Data:       p.rawStr("data"),
		EOF:        p.boolean("eof"),
	}
	if err := chunk.Validate(); err != nil {
		return nil, invalidParams(err.Error())
	}
	if err := b.postUIBounded(ctx, func() error {
		return mapDeclarativeError(b.sh.wb.ade.DeclarativeHost().AppendStreamChunk(chunk))
	}); err != nil {
		return nil, err
	}
	return map[string]any{"stream_id": chunk.StreamID, "chunk_seq": chunk.ChunkSeq, "accepted": true}, nil
}

func (b *DesktopBridge) handleStatusUpdate(ctx context.Context, raw json.RawMessage) (any, error) {
	env, err := decodeObj(raw, "status update")
	if err != nil {
		return nil, err
	}
	p, err := decodeObj(env.raw("params", "args"), "status update")
	if err != nil {
		return nil, err
	}
	switch op := env.str("op"); op {
	case "ui.toast":
		return b.execUIToast(ctx, p)
	case "ui.status.set":
		return b.applyStatusUpdate(ctx, op, p, func(scope, key string) (bool, func() bool) {
			pill := kit.StatusPill{
				Scope: scope, Key: key, Label: p.rawStr("label"), Tone: p.rawStr("tone"),
				Color: p.rawStr("color"), Icon: p.rawStr("icon"), Priority: p.i(0, "priority"),
			}
			return b.sh.statusPills.MatchesPill(pill), func() bool { return b.sh.statusPills.SetPill(pill) }
		})
	case "ui.progress.set":
		return b.applyStatusUpdate(ctx, op, p, func(scope, key string) (bool, func() bool) {
			prog := kit.StatusProgress{Scope: scope, Key: key, Value: p.f64("value"), Label: p.rawStr("label")}
			return b.sh.statusPills.MatchesProgress(prog), func() bool { return b.sh.statusPills.SetProgress(prog) }
		})
	default:
		return nil, invalidParams(fmt.Sprintf("unknown status op %q", op))
	}
}

func (b *DesktopBridge) execUIToast(ctx context.Context, p rawObj) (any, error) {
	msg := p.str("message")
	if msg == "" {
		return nil, invalidParams("ui.toast requires message")
	}
	if b.sh.toasts == nil {
		return nil, unavailableErr("toast host unavailable")
	}
	item := kit.ToastItem{
		Title:       p.str("title"),
		Message:     msg,
		Tone:        kit.NormalizeToastTone(kit.ToastTone(p.str("level", "tone"))),
		TargetTabID: p.str("tab_id", "target_tab_id"),
	}
	if ttlMs := p.i(0, "ttl_ms"); ttlMs > 0 {
		item.TTL = time.Duration(ttlMs) * time.Millisecond
	} else if ttlMs < 0 {
		item.TTL = -1
	}
	return postUIResult(b, ctx, func() (map[string]any, error) {
		return map[string]any{"toast_id": b.sh.toasts.Push(item), "visible": len(b.sh.toasts.Visible()), "focused": false}, nil
	})
}

func (b *DesktopBridge) applyStatusUpdate(
	ctx context.Context, op string, p rawObj, build func(scope, key string) (matched bool, apply func() bool),
) (any, error) {
	key := p.str("key")
	if key == "" {
		return nil, invalidParams(op + " requires key")
	}
	if b.sh.statusPills == nil {
		return nil, unavailableErr("status store unavailable")
	}
	scope := "global"
	for _, s := range [][2]string{{"", "scope"}, {"tab:", "tab_id"}, {"workspace:", "workspace_id"}, {"project:", "project_id"}} {
		if v := p.str(s[1]); v != "" {
			scope = s[0] + v
			break
		}
	}
	matched, apply := build(scope, key)
	if matched {
		return map[string]any{"scope": scope, "key": key, "changed": false, "deduped": true}, nil
	}
	changed, err := postUIResult(b, ctx, func() (bool, error) { return apply(), nil })
	if err != nil {
		return nil, err
	}
	return map[string]any{"scope": scope, "key": key, "changed": changed, "deduped": !changed}, nil
}

func mapDeclarativeError(err error) error {
	if err == nil {
		return nil
	}
	var revErr *declarative.RevisionConflictError
	if errors.As(err, &revErr) || errors.Is(err, viewsv1.ErrStaleRevision) {
		return rpcErr(rpcv1.CodeStaleRevision, err.Error())
	}
	var draftErr *declarative.DraftConflictError
	if errors.As(err, &draftErr) || errors.Is(err, viewsv1.ErrDraftProtected) {
		return rpcErr(rpcv1.CodeOperationConflict, err.Error())
	}
	if errors.Is(err, viewsv1.ErrInvalidEnvelope) ||
		errors.Is(err, viewsv1.ErrInvalidViewKind) ||
		errors.Is(err, viewsv1.ErrInvalidRevision) ||
		errors.Is(err, viewsv1.ErrInvalidStreamChunk) ||
		errors.Is(err, declarative.ErrUnsupportedSpec) {
		return invalidParams(err.Error())
	}
	return err
}

func (b *DesktopBridge) resolveBotChatSessionByIDs(botID, sessionID string) (*chatui.SessionState, string) {
	if b.sh == nil || b.sh.wb == nil || b.sh.wb.ade == nil {
		return nil, ""
	}
	cleanSess := strings.TrimSpace(sessionID)
	cleanBot := strings.TrimSpace(botID)
	if cleanSess != "" {
		if !isBotChatSessionID(cleanSess) {
			return nil, ""
		}
		if sess := b.sh.wb.ade.ChatSession(cleanSess); sess != nil && sess.EnableOpenUI {
			return sess, chatTabPrefix + cleanSess
		}
		if cleanBot == "" {
			return nil, ""
		}
	}
	if cleanBot != "" {
		if activeTabID := strings.TrimSpace(b.sh.ActiveChatTabID()); activeTabID != "" && b.sh.chatTabs != nil {
			if entry, _, ok := findChatTab(b.sh.chatTabs.Peek(), activeTabID); ok &&
				b.sh.sessionMatchesBotID(entry.SessionID, cleanBot) {
				if sess := b.sh.wb.ade.ChatSession(entry.SessionID); sess != nil && sess.EnableOpenUI {
					return sess, entry.ID
				}
			}
		}
		if b.sh.chatTabs != nil {
			for _, entry := range b.sh.chatTabs.Peek() {
				if b.sh.sessionMatchesBotID(entry.SessionID, cleanBot) {
					if sess := b.sh.wb.ade.ChatSession(entry.SessionID); sess != nil && sess.EnableOpenUI {
						return sess, entry.ID
					}
				}
			}
		}
		var matched *chatui.SessionState
		b.sh.wb.ade.ForEachChatSession(func(candidate *chatui.SessionState) {
			if matched != nil || candidate == nil || !candidate.EnableOpenUI {
				return
			}
			if b.sh.sessionMatchesBotID(candidate.SessionID, cleanBot) {
				matched = candidate
			}
		})
		if matched != nil {
			return matched, chatTabPrefix + matched.SessionID
		}
		return nil, ""
	}
	if activeTabID := strings.TrimSpace(b.sh.ActiveChatTabID()); activeTabID != "" && b.sh.chatTabs != nil {
		if entry, _, ok := findChatTab(b.sh.chatTabs.Peek(), activeTabID); ok && isBotChatSessionID(entry.SessionID) {
			if sess := b.sh.wb.ade.ChatSession(entry.SessionID); sess != nil && sess.EnableOpenUI {
				return sess, entry.ID
			}
		}
	}
	return nil, ""
}

func (b *DesktopBridge) clearDeletedCanvasOnSession(sess *chatui.SessionState, deletedID string) {
	if sess == nil || deletedID == "" {
		return
	}
	b.sh.removeCanvasSummary(sess, deletedID)
	if sess.CanvasID == nil || strings.TrimSpace(sess.CanvasID.Peek()) != deletedID {
		return
	}
	b.sh.nextCanvasActiveSeq(sess.SessionID)
	sess.CanvasID.Set("")
	if sess.CanvasSurfaceID != nil {
		sess.CanvasSurfaceID.Set("")
	}
	if sess.CanvasTitle != nil {
		sess.CanvasTitle.Set("")
	}
	if sess.CanvasSource != nil {
		sess.CanvasSource.Set("")
	}
	if sess.CanvasRevision != nil {
		sess.CanvasRevision.Set(0)
	}
	if sess.CanvasBoardID != nil {
		sess.CanvasBoardID.Set("")
	}
	if sess.CanvasCanUndo != nil {
		sess.CanvasCanUndo.Set(false)
	}
	sess.CloseCanvas()
}

func (b *DesktopBridge) handleCanvasSync(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Open      bool                  `json:"open"`
		BotID     string                `json:"bot_id,omitempty"`
		SessionID string                `json:"session_id,omitempty"`
		Canvas    *bothome.CanvasRecord `json:"canvas,omitempty"`
		DeletedID string                `json:"deleted_id,omitempty"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParams("invalid desktop.canvas.sync params: " + err.Error())
		}
	}
	botID := strings.TrimSpace(params.BotID)
	sessionID := strings.TrimSpace(params.SessionID)
	if params.Canvas != nil {
		botID = firstNonEmptyString(botID, params.Canvas.BotID)
		sessionID = firstNonEmptyString(sessionID, params.Canvas.SessionID)
	}
	return postUIResult(b, ctx, func() (map[string]any, error) {
		deletedID := strings.TrimSpace(params.DeletedID)
		if deletedID != "" {
			var targets []*chatui.SessionState
			if sessionID != "" {
				if sess, _ := b.resolveBotChatSessionByIDs(botID, sessionID); sess != nil {
					targets = append(targets, sess)
				}
			} else if botID != "" && b.sh.wb != nil && b.sh.wb.ade != nil {
				b.sh.wb.ade.ForEachChatSession(func(candidate *chatui.SessionState) {
					if candidate != nil && candidate.EnableOpenUI && b.sh.sessionMatchesBotID(candidate.SessionID, botID) {
						targets = append(targets, candidate)
					}
				})
			} else if sess, _ := b.resolveBotChatSessionByIDs("", ""); sess != nil {
				targets = append(targets, sess)
			}
			if len(targets) == 0 {
				return map[string]any{"ok": true, "synced": false}, nil
			}
			for _, target := range targets {
				b.clearDeletedCanvasOnSession(target, deletedID)
				b.sh.refreshBotCanvasesAsync(target, botID)
			}
			return map[string]any{"ok": true, "synced": true, "session_id": targets[0].SessionID}, nil
		}

		sess, _ := b.resolveBotChatSessionByIDs(botID, sessionID)
		if sess == nil && params.Open && botID != "" && b.sh.BotsEnabled() &&
			(sessionID == "" || isBotChatSessionID(sessionID)) {
			extractedChat := ""
			prefix := "bot-" + botID + "-"
			if rest, ok := strings.CutPrefix(sessionID, prefix); ok && strings.TrimSpace(rest) != "" {
				extractedChat = strings.TrimSpace(rest)
			}
			chatID := firstNonEmptyString(extractedChat, b.sh.firstKnownChatForBot(botID), "default")
			if tabID := b.sh.OpenBotChatTab(botID, chatID, "", false); tabID != "" {
				sess = b.sh.ChatSessionForTab(tabID)
			}
		}
		if sess == nil {
			return map[string]any{"ok": true, "synced": false}, nil
		}
		if params.Canvas != nil {
			rec := *params.Canvas
			curID := ""
			if sess.CanvasID != nil {
				curID = strings.TrimSpace(sess.CanvasID.Peek())
			}
			recID := strings.TrimSpace(rec.ID)
			differentOpen := !params.Open && sess.CanvasOpen != nil && sess.CanvasOpen.Peek() &&
				curID != "" && recID != "" && curID != recID
			if !differentOpen {
				b.sh.nextCanvasActiveSeq(sess.SessionID)
				sess.SyncCanvas(rec, params.Open)
			}
			b.sh.upsertCanvasSummary(sess, rec)
		}
		b.sh.refreshBotCanvasesAsync(sess, botID)
		return map[string]any{"ok": true, "synced": true, "session_id": sess.SessionID}, nil
	})
}

func (b *DesktopBridge) handleBoardSync(ctx context.Context, raw json.RawMessage) (any, error) {
	var params struct {
		Boards []bothome.BoardRecord `json:"boards"`
	}
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &params); err != nil {
			return nil, invalidParams("invalid desktop.board.sync params: " + err.Error())
		}
	}
	boardsCopy := slices.Clone(params.Boards)
	deactGen := b.sh.surfaceDeactGen.Load()
	return postUIResult(b, ctx, func() (map[string]any, error) {
		if b.sh.surfaceDeactGen.Load() != deactGen {
			return map[string]any{"ok": true, "count": 0}, nil
		}
		if len(boardsCopy) > 0 {
			b.sh.livestreamSuspended.Store(false)
		}
		b.sh.boardsSyncSeq.Add(1)
		if b.sh.boardsSig != nil {
			b.sh.boardsSig.Set(boardsCopy)
		}
		b.sh.pruneCanvasBoardLinksUI(boardsCopy)
		return map[string]any{"ok": true, "count": len(boardsCopy)}, nil
	})
}
