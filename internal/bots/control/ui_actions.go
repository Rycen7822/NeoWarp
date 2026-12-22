package control

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/pathguard"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

// UIActionKind enumerates controlled NeoWarp desktop UI self-control operations.
type UIActionKind string

const (
	UIActionFileOpen        UIActionKind = "file.open"
	UIActionFileDiff        UIActionKind = "file.diff"
	UIActionFileOpenChanged UIActionKind = "file.open_changed"
	UIActionBotChatsOpen    UIActionKind = "bot.chats.open"
	UIActionOfferProposal   UIActionKind = "offer.proposal"
	UIActionRenderPrompt    UIActionKind = "ui.render_prompt"
	UIActionPreviewCapture  UIActionKind = "ui.preview_capture"
)

type UIActionStatus string

const (
	UIStatusExecuted             UIActionStatus = "executed"
	UIStatusConfirmationRequired UIActionStatus = "confirmation_required"
	UIStatusDenied               UIActionStatus = "denied"
)

var (
	// ErrRendererUnavailable indicates no desktop renderer is attached to open tabs.
	ErrRendererUnavailable = errors.New("bots/control: desktop renderer unavailable")
	// ErrUIActionDenied indicates policy.InitiatorKind or path guard denied the UI action.
	ErrUIActionDenied      = errors.New("bots/control: UI action denied by policy")
	ErrUnattendedL3Blocked = errors.New("bots/control: unattended L3 action blocked even with auto-approve")
)

type UIActionRequest struct {
	Kind             UIActionKind         `json:"kind"`
	BotID            string               `json:"bot_id,omitempty"`
	SessionID        string               `json:"session_id,omitempty"`
	Initiator        policy.InitiatorKind `json:"initiator,omitempty"`
	WorktreeRoot     string               `json:"worktree_root,omitempty"`
	WorktreeSelector string               `json:"worktree_selector,omitempty"`
	Path             string               `json:"path,omitempty"`
	Line             int                  `json:"line,omitempty"`
	Column           int                  `json:"column,omitempty"`
	Staged           bool                 `json:"staged,omitempty"`
	Mode             string               `json:"mode,omitempty"`
	ChatID           string               `json:"chat_id,omitempty"`
	Focus            bool                 `json:"focus,omitempty"`
	OfferKind        string               `json:"offer_kind,omitempty"`
	OfferTitle       string               `json:"offer_title,omitempty"`
	OfferSummary     string               `json:"offer_summary,omitempty"`
	OfferPayload     map[string]any       `json:"offer_payload,omitempty"`
	PromptID         string               `json:"prompt_id,omitempty"`
	PromptTitle      string               `json:"prompt_title,omitempty"`
	OpenUISource     string               `json:"openui_source,omitempty"`
	PromptSchema     map[string]any       `json:"prompt_schema,omitempty"`
	AllowNoteOnly    bool                 `json:"allow_note_only,omitempty"`
	TimeoutMs        int64                `json:"timeout_ms,omitempty"`
	CaptureKind      string               `json:"capture_kind,omitempty"`
	CaptureSource    string               `json:"capture_source,omitempty"`
	CaptureWidth     int                  `json:"capture_width,omitempty"`
	CaptureHeight    int                  `json:"capture_height,omitempty"`
	CaptureDark      bool                 `json:"capture_dark,omitempty"`
	PolicyAction     policy.ActionKind    `json:"policy_action,omitempty"`
	RiskLevel        policy.Level         `json:"risk_level,omitempty"`
}

// ConfirmationCard describes a pending owner approval card emitted when
// bots_auto_approve_ui_actions is false.
type ConfirmationCard struct {
	CardID  string          `json:"card_id"`
	Kind    UIActionKind    `json:"kind"`
	Title   string          `json:"title"`
	Summary string          `json:"summary"`
	Request UIActionRequest `json:"request"`
}

type UIActionReceipt struct {
	TabID               string   `json:"tab_id,omitempty"`
	Focused             bool     `json:"focused"`
	Opened              []string `json:"opened,omitempty"`
	CapturePNGBase64    string   `json:"capture_png_base64,omitempty"`
	CaptureWidth        int      `json:"capture_width,omitempty"`
	CaptureHeight       int      `json:"capture_height,omitempty"`
	CaptureDiagnostics  []string `json:"capture_diagnostics,omitempty"`
	CaptureOverflowHint bool     `json:"capture_overflow_hint,omitempty"`
}

type UIActionOutcome struct {
	Status       UIActionStatus    `json:"status"`
	AutoApproved bool              `json:"auto_approved"`
	Focused      bool              `json:"focused"`
	Reason       string            `json:"reason,omitempty"`
	Receipt      *UIActionReceipt  `json:"receipt,omitempty"`
	Card         *ConfirmationCard `json:"card,omitempty"`
}

// UIActionExecutor applies validated UI actions in the active desktop shell.
type UIActionExecutor interface {
	ExecuteUIAction(ctx context.Context, req UIActionRequest) (UIActionReceipt, error)
}

type UIActionExecutorFunc func(ctx context.Context, req UIActionRequest) (UIActionReceipt, error)

func (f UIActionExecutorFunc) ExecuteUIAction(ctx context.Context, req UIActionRequest) (UIActionReceipt, error) {
	return f(ctx, req)
}

// DesktopBridgeCaller abstracts the reverse IPC channel to an attached desktop UI host.
type DesktopBridgeCaller interface {
	HasDesktop() bool
	CallDesktop(ctx context.Context, method string, params any, out any) error
}

// DesktopBridgeUIExecutor forwards validated UI actions to the active desktop
// bridge over IPC, returning ErrRendererUnavailable when no desktop is attached.
type DesktopBridgeUIExecutor struct {
	bridge DesktopBridgeCaller
}

func NewDesktopBridgeUIExecutor(bridge DesktopBridgeCaller) *DesktopBridgeUIExecutor {
	return &DesktopBridgeUIExecutor{bridge: bridge}
}

func (e *DesktopBridgeUIExecutor) ExecuteUIAction(ctx context.Context, req UIActionRequest) (UIActionReceipt, error) {
	if e == nil || e.bridge == nil || !e.bridge.HasDesktop() {
		return UIActionReceipt{}, ErrRendererUnavailable
	}
	var receipt UIActionReceipt
	if err := e.bridge.CallDesktop(ctx, rpcv1.MethodDesktopUIExecute, req, &receipt); err != nil {
		if errors.Is(err, ipc.ErrNoDesktopRegistered) {
			return UIActionReceipt{}, ErrRendererUnavailable
		}
		return UIActionReceipt{}, err
	}
	return receipt, nil
}

type UIActionConfig struct {
	AutoApproveUIActions func() bool
	PolicyEngine         *policy.Engine
	Executor             UIActionExecutor
	DB                   *sql.DB
	Now                  func() time.Time
}

// UIActionController enforces background-first defaults, bots_auto_approve_ui_actions,
// and hard unattended LevelL3 protection across all NeoWarp UI self-control actions.
type UIActionController struct {
	autoApproveFn func() bool
	engine        *policy.Engine
	executor      UIActionExecutor
	db            *sql.DB
	nowFn         func() time.Time
}

func NewUIActionController(cfg UIActionConfig) *UIActionController {
	autoFn := cfg.AutoApproveUIActions
	if autoFn == nil {
		autoFn = func() bool { return false }
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &UIActionController{
		autoApproveFn: autoFn,
		engine:        cfg.PolicyEngine,
		executor:      cfg.Executor,
		db:            cfg.DB,
		nowFn:         nowFn,
	}
}

// Dispatch validates req, applies policy.InitiatorKind hard fuses, checks
// bots_auto_approve_ui_actions, and either emits a ConfirmationCard or invokes
// the configured UIActionExecutor.
func (c *UIActionController) Dispatch(ctx context.Context, req UIActionRequest) (UIActionOutcome, error) {
	norm, err := normalizeAndValidateUIAction(req)
	if err != nil {
		return UIActionOutcome{}, err
	}
	initiator := norm.Initiator.Effective()
	if !initiator.Valid() {
		return UIActionOutcome{}, fmt.Errorf("%w: invalid initiator %q", ErrInvalidArgument, norm.Initiator)
	}

	if initiator == policy.InitiatorMemoryTidy {
		c.recordAudit(ctx, norm, initiator, string(policy.LevelL0), "deny", "memory_tidy_tools_forbidden")
		return UIActionOutcome{Status: UIStatusDenied, Reason: "memory_tidy forbids all tool actions"}, ErrUIActionDenied
	}
	if initiator == policy.InitiatorLookAround &&
		(norm.Focus || norm.Kind == UIActionOfferProposal ||
			norm.Kind == UIActionBotChatsOpen || norm.Kind == UIActionRenderPrompt) {
		c.recordAudit(ctx, norm, initiator, string(policy.LevelL0), "deny", "look_around_read_only_only")
		return UIActionOutcome{Status: UIStatusDenied, Reason: "look_around permits only background file views"}, ErrUIActionDenied
	}
	if isFilesystemUIAction(norm.Kind) && initiator != policy.InitiatorPerson && norm.WorktreeRoot == "" {
		c.recordAudit(ctx, norm, initiator, string(policy.LevelL0), "deny", "worktree_root_required")
		return UIActionOutcome{
			Status: UIStatusDenied,
			Reason: "worktree_root is required for non-person file actions",
		}, ErrUIActionDenied
	}

	effLevel, err := c.evaluateRiskLevel(ctx, norm, initiator)
	if err != nil {
		c.recordAudit(ctx, norm, initiator, string(policy.LevelL3), "deny", err.Error())
		return UIActionOutcome{Status: UIStatusDenied, Reason: err.Error()}, err
	}

	requiresConfirm := norm.Focus || norm.Kind == UIActionOfferProposal || effLevel == policy.LevelL3
	autoApprove := c.autoApproveFn()

	if effLevel == policy.LevelL3 {
		if initiator.IsUnattended() {
			c.recordAudit(ctx, norm, initiator, string(policy.LevelL3), "deny", "unattended_l3_blocked")
			return UIActionOutcome{
				Status: UIStatusDenied,
				Reason: "unattended L3 action is blocked regardless of bots_auto_approve_ui_actions",
			}, ErrUnattendedL3Blocked
		}
		card := buildConfirmationCard(norm)
		c.recordAudit(ctx, norm, initiator, string(policy.LevelL3), "confirm_required", "l3_explicit_human_approval")
		return UIActionOutcome{
			Status: UIStatusConfirmationRequired,
			Reason: "L3 action always requires explicit human confirmation",
			Card:   &card,
		}, nil
	}

	if requiresConfirm && !autoApprove {
		card := buildConfirmationCard(norm)
		c.recordAudit(ctx, norm, initiator, string(effLevel), "confirm_required", "bots_auto_approve_ui_actions_off")
		return UIActionOutcome{
			Status: UIStatusConfirmationRequired,
			Reason: "confirmation card emitted (bots_auto_approve_ui_actions is off)",
			Card:   &card,
		}, nil
	}

	if c.executor == nil {
		return UIActionOutcome{}, ErrRendererUnavailable
	}
	receipt, err := c.executor.ExecuteUIAction(ctx, norm)
	if err != nil {
		return UIActionOutcome{}, err
	}
	autoApproved := requiresConfirm && autoApprove
	decision := "executed_background"
	if autoApproved {
		decision = "auto_approved"
	}
	c.recordAudit(ctx, norm, initiator, string(effLevel), decision, "")
	return UIActionOutcome{
		Status:       UIStatusExecuted,
		AutoApproved: autoApproved,
		Focused:      receipt.Focused,
		Receipt:      &receipt,
	}, nil
}

func (c *UIActionController) evaluateRiskLevel(
	ctx context.Context,
	req UIActionRequest,
	initiator policy.InitiatorKind,
) (policy.Level, error) {
	level := req.RiskLevel
	if req.PolicyAction != "" {
		actionLvl, err := policy.RequiredLevel(req.PolicyAction)
		if err != nil {
			return policy.LevelL3, fmt.Errorf("%w: %v", ErrUIActionDenied, err)
		}
		if !level.Valid() || actionLvl.Exceeds(level) {
			level = actionLvl
		}
		if c.engine != nil {
			evalRoot := req.WorktreeRoot
			if evalRoot == "" {
				evalRoot = "/neowarp-ui-action"
			}
			dec, eerr := c.engine.Evaluate(ctx, policy.ActionRequest{
				RequestID:    newCtrlID("ui"),
				RunID:        nonEmptyOrDefault(req.SessionID, "ui-action"),
				StepID:       string(req.Kind),
				BotID:        req.BotID,
				Initiator:    initiator,
				Action:       req.PolicyAction,
				WorktreeRoot: evalRoot,
				PlanDigest:   "ui:" + string(req.Kind),
				PlanMaxLevel: level,
				RequestedAt:  c.nowFn().UTC(),
			}, nil)
			if eerr != nil {
				return policy.LevelL3, eerr
			}
			if dec.Outcome == policy.DecisionDeny {
				if dec.ReasonCode == "unattended_l3_blocked" {
					return policy.LevelL3, ErrUnattendedL3Blocked
				}
				return level, fmt.Errorf("%w: %s", ErrUIActionDenied, dec.Reason)
			}
		}
	}
	if !level.Valid() {
		if req.Kind == UIActionOfferProposal {
			level = policy.LevelL1
		} else {
			level = policy.LevelL0
		}
	}
	if level == policy.LevelL3 && initiator.IsUnattended() {
		return policy.LevelL3, ErrUnattendedL3Blocked
	}
	return level, nil
}

func (c *UIActionController) recordAudit(
	ctx context.Context,
	req UIActionRequest,
	initiator policy.InitiatorKind,
	riskLevel, decision, reason string,
) {
	detail := map[string]any{
		"kind":         req.Kind,
		"path":         req.Path,
		"chat_id":      req.ChatID,
		"focus":        req.Focus,
		"offer_kind":   req.OfferKind,
		"prompt_id":    req.PromptID,
		"mode":         req.Mode,
		"capture_kind": req.CaptureKind,
		"reason":       reason,
	}
	insertAuditEvent(ctx, c.db, c.nowFn, req.BotID, req.SessionID, initiator, string(req.Kind), riskLevel, decision, detail)
}

func normalizeAndValidateUIAction(req UIActionRequest) (UIActionRequest, error) {
	out := req
	out.WorktreeRoot = strings.TrimSpace(out.WorktreeRoot)
	out.Path = strings.TrimSpace(out.Path)
	out.ChatID = strings.TrimSpace(out.ChatID)
	out.Mode = strings.ToLower(strings.TrimSpace(out.Mode))
	out.OfferKind = strings.ToLower(strings.TrimSpace(out.OfferKind))
	out.OfferTitle = strings.TrimSpace(out.OfferTitle)
	out.OfferSummary = strings.TrimSpace(out.OfferSummary)

	switch out.Kind {
	case UIActionFileOpen:
		if out.Path == "" {
			return out, fmt.Errorf("%w: file.open requires path", ErrInvalidArgument)
		}
		if out.Column > 0 && out.Line <= 0 {
			return out, fmt.Errorf("%w: --column requires --line", ErrInvalidArgument)
		}
		if out.Line < 0 || out.Column < 0 {
			return out, fmt.Errorf("%w: line and column must be >= 1", ErrInvalidArgument)
		}
		resolved, err := checkPathWithinWorktree(out.WorktreeRoot, out.Path)
		if err != nil {
			return out, err
		}
		out.Path = resolved
	case UIActionFileDiff:
		if out.Path == "" {
			return out, fmt.Errorf("%w: file.diff requires path", ErrInvalidArgument)
		}
		resolved, err := checkPathWithinWorktree(out.WorktreeRoot, out.Path)
		if err != nil {
			return out, err
		}
		out.Path = resolved
	case UIActionFileOpenChanged:
		if out.Mode == "" {
			out.Mode = "diff"
		}
		if out.Mode != "edit" && out.Mode != "diff" && out.Mode != "both" {
			return out, fmt.Errorf("%w: invalid open-changed mode %q", ErrInvalidArgument, out.Mode)
		}
		if out.WorktreeRoot != "" {
			if _, err := pathguard.ResolveRootDir(out.WorktreeRoot, "worktree_root"); err != nil {
				return out, fmt.Errorf("%w: %v", ErrUIActionDenied, err)
			}
		}
	case UIActionBotChatsOpen:
		if out.ChatID == "" {
			return out, fmt.Errorf("%w: bot.chats.open requires chat_id", ErrInvalidArgument)
		}
	case UIActionOfferProposal:
		if out.OfferKind == "" || out.OfferTitle == "" {
			return out, fmt.Errorf("%w: offer.proposal requires offer_kind and offer_title", ErrInvalidArgument)
		}
	case UIActionRenderPrompt:
		out.PromptID = strings.TrimSpace(out.PromptID)
		out.PromptTitle = strings.TrimSpace(out.PromptTitle)
		out.OpenUISource = strings.TrimSpace(out.OpenUISource)
		if out.Mode == "" {
			out.Mode = UIPromptModeAwaitAnswer
		}
		if out.Mode != UIPromptModeAwaitAnswer && out.Mode != UIPromptModeAnswerLater {
			return out, fmt.Errorf("%w: invalid ui.render_prompt mode %q", ErrInvalidArgument, out.Mode)
		}
		if out.OpenUISource == "" && len(out.PromptSchema) > 0 {
			built, err := BuildOpenUIFromJSONSchema(out.PromptTitle, out.PromptSchema)
			if err != nil {
				return out, err
			}
			out.OpenUISource = built
		}
		if out.OpenUISource == "" {
			return out, fmt.Errorf("%w: ui.render_prompt requires openui_source or prompt_schema", ErrInvalidArgument)
		}
		if out.TimeoutMs < 0 {
			return out, fmt.Errorf("%w: timeout_ms must be >= 0", ErrInvalidArgument)
		}
	case UIActionPreviewCapture:
		out.Focus = false
		out.CaptureKind = strings.ToLower(strings.TrimSpace(out.CaptureKind))
		if out.CaptureKind == "" {
			out.CaptureKind = "openui"
		}
		switch out.CaptureKind {
		case "openui", "svg", "diagram", "math":
		default:
			return out, fmt.Errorf("%w: unsupported capture_kind %q", ErrInvalidArgument, req.CaptureKind)
		}
		if strings.TrimSpace(out.CaptureSource) == "" {
			return out, fmt.Errorf("%w: ui.preview_capture requires capture_source", ErrInvalidArgument)
		}
		if out.CaptureWidth < 0 || out.CaptureHeight < 0 {
			return out, fmt.Errorf("%w: capture dimensions must be >= 0", ErrInvalidArgument)
		}
	default:
		return out, fmt.Errorf("%w: unknown UI action kind %q", ErrInvalidArgument, out.Kind)
	}
	return out, nil
}

func isFilesystemUIAction(kind UIActionKind) bool {
	return kind == UIActionFileOpen || kind == UIActionFileDiff || kind == UIActionFileOpenChanged
}

func checkPathWithinWorktree(worktreeRoot, targetPath string) (string, error) {
	root := strings.TrimSpace(worktreeRoot)
	if root == "" {
		return targetPath, nil
	}
	if strings.ContainsAny(targetPath, "\x00\r\n") {
		return "", fmt.Errorf("%w: path %q contains invalid control characters", ErrUIActionDenied, targetPath)
	}
	if !filepath.IsAbs(targetPath) && isDriveOrRootRelativePath(targetPath) {
		return "", fmt.Errorf("%w: path %q escapes worktree %q", ErrUIActionDenied, targetPath, root)
	}
	canonicalRoot, err := pathguard.ResolveRootDir(root, "worktree_root")
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUIActionDenied, err)
	}
	cleanRoot := filepath.Clean(root)
	joined := targetPath
	if !filepath.IsAbs(joined) {
		joined = filepath.Join(cleanRoot, targetPath)
	}
	joined = filepath.Clean(joined)
	rel, err := filepath.Rel(cleanRoot, joined)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path %q escapes worktree %q", ErrUIActionDenied, targetPath, cleanRoot)
	}
	return verifySubpathWithinCanonicalRoot(canonicalRoot, filepath.Join(canonicalRoot, rel), targetPath, 0)
}

func isDriveOrRootRelativePath(p string) bool {
	if strings.HasPrefix(p, `\`) || strings.HasPrefix(p, `/`) || filepath.VolumeName(p) != "" {
		return true
	}
	if len(p) >= 2 && p[1] == ':' && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) {
		return true
	}
	return false
}

func verifySubpathWithinCanonicalRoot(canonicalRoot, candidate, origPath string, depth int) (string, error) {
	if depth > 16 {
		return "", fmt.Errorf("%w: too many symlink/junction hops for %q", ErrUIActionDenied, origPath)
	}
	cleanCand := filepath.Clean(candidate)
	if cleanCand != canonicalRoot && !pathguard.IsStrictlyWithinRoot(canonicalRoot, cleanCand) {
		return "", fmt.Errorf("%w: symlink/junction %q escapes worktree %q", ErrUIActionDenied, origPath, canonicalRoot)
	}
	if cleanCand == canonicalRoot {
		return canonicalRoot, nil
	}
	rel, err := filepath.Rel(canonicalRoot, cleanCand)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("%w: path %q escapes worktree %q", ErrUIActionDenied, origPath, canonicalRoot)
	}
	parts := strings.Split(rel, string(filepath.Separator))
	curr := canonicalRoot
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		curr = filepath.Join(curr, seg)
		info, lerr := os.Lstat(curr)
		if lerr != nil {
			if errors.Is(lerr, os.ErrNotExist) {
				finalPath := curr
				for _, rem := range parts[i+1:] {
					if rem != "" && rem != "." {
						finalPath = filepath.Join(finalPath, rem)
					}
				}
				finalPath = filepath.Clean(finalPath)
				if finalPath != canonicalRoot && !pathguard.IsStrictlyWithinRoot(canonicalRoot, finalPath) {
					return "", fmt.Errorf("%w: path %q escapes worktree %q", ErrUIActionDenied, origPath, canonicalRoot)
				}
				return finalPath, nil
			}
			return "", fmt.Errorf("%w: lstat %q: %v", ErrUIActionDenied, curr, lerr)
		}
		if pathguard.IsSymlinkOrReparsePoint(info) {
			dest, rerr := os.Readlink(curr)
			if rerr != nil {
				return "", fmt.Errorf("%w: unreadable reparse point %q: %v", ErrUIActionDenied, curr, rerr)
			}
			if !filepath.IsAbs(dest) {
				dest = filepath.Join(filepath.Dir(curr), dest)
			}
			dest = filepath.Clean(dest)
			nextCurr, verr := verifySubpathWithinCanonicalRoot(canonicalRoot, dest, origPath, depth+1)
			if verr != nil {
				return "", verr
			}
			curr = nextCurr
		}
	}
	return curr, nil
}

func buildConfirmationCard(req UIActionRequest) ConfirmationCard {
	title := req.OfferTitle
	if title == "" {
		title = fmt.Sprintf("Confirm %s", req.Kind)
	}
	summary := req.OfferSummary
	if summary == "" {
		switch req.Kind {
		case UIActionFileOpen, UIActionFileDiff:
			summary = fmt.Sprintf("Open %s (focus=%v)", req.Path, req.Focus)
		case UIActionFileOpenChanged:
			summary = fmt.Sprintf("Open changed files in %s mode (focus=%v)", req.Mode, req.Focus)
		case UIActionBotChatsOpen:
			summary = fmt.Sprintf("Open chat %s (focus=%v)", req.ChatID, req.Focus)
		case UIActionRenderPrompt:
			label := req.PromptTitle
			if label == "" {
				label = req.PromptID
			}
			summary = fmt.Sprintf("Render UI prompt %q (%s, focus=%v)", label, req.Mode, req.Focus)
		case UIActionPreviewCapture:
			summary = fmt.Sprintf("Capture offscreen %s preview (%dx%d)", req.CaptureKind, req.CaptureWidth, req.CaptureHeight)
		default:
			summary = fmt.Sprintf("Approve %s", req.OfferKind)
		}
	}
	return ConfirmationCard{
		CardID:  newCtrlID("card"),
		Kind:    req.Kind,
		Title:   title,
		Summary: summary,
		Request: req,
	}
}

func nonEmptyOrDefault(s, fallback string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return fallback
}
