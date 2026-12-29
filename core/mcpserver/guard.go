package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/Rycen7822/NeoWarp/core/controlspec"
)

// CrossProjectAuthorizer resolves server-trusted human confirmation for a
// cross-project or unbound external request without trusting client arguments.
type CrossProjectAuthorizer func(
	ctx context.Context,
	caller CallerIdentity,
	op controlspec.Operation,
	args map[string]any,
	guardErr *GuardError,
) (bool, error)

var (
	ErrRecursiveSelfPrompt              = errors.New("mcpserver: recursive self-prompting to caller session is forbidden")
	ErrCrossProjectConfirmationRequired = errors.New("mcpserver: cross-project access requires explicit confirmation")
)

// GuardError provides a structured machine-readable rejection payload for D4
// scope and anti-recursion violations so callers or UI can display prompts.
type GuardError struct {
	Cause                error  `json:"-"`
	ErrorCode            string `json:"error_code"`
	ConfirmationRequired bool   `json:"confirmation_required,omitempty"`
	ApprovalID           string `json:"approval_id,omitempty"`
	Operation            string `json:"operation"`
	CallerProjectID      string `json:"caller_project_id,omitempty"`
	CallerWorkspaceID    string `json:"caller_workspace_id,omitempty"`
	TargetProjectID      string `json:"target_project_id,omitempty"`
	TargetWorkspaceID    string `json:"target_workspace_id,omitempty"`
	Message              string `json:"message"`
}

func (e *GuardError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return e.Message
}

func (e *GuardError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// ValidateDispatchScope enforces D4 anti-recursion and project/workspace scope
// boundaries before invoking the control-plane Dispatcher.
func ValidateDispatchScope(caller CallerIdentity, op controlspec.Operation, args map[string]any) error {
	if isMessagingOp(op.Name) {
		callerSession := strings.TrimSpace(caller.SessionID)
		callerWorker := strings.TrimSpace(caller.WorkerID)
		targetMaps := []map[string]any{args}
		targetKeys := []string{"target_session_id", "session_id"}
		checkSelf := true
		if controlspec.IsBotCollabOp(op.Name) {
			if !strings.EqualFold(firstStringArg(args, "action"), "send") {
				checkSelf = false
			} else if nested, ok := args["params"].(map[string]any); ok {
				targetMaps = []map[string]any{nested, args}
			}
		}
		if op.Name == "bot.orchestration.send" {
			targetKeys = append(targetKeys, "worker_id", "to_handle")
		}
		if checkSelf {
			for _, m := range targetMaps {
				for _, k := range targetKeys {
					target := firstStringArg(m, k)
					if target == "" {
						continue
					}
					if callerSession != "" && target == callerSession {
						return &GuardError{
							Cause:     ErrRecursiveSelfPrompt,
							ErrorCode: "recursive_self_prompt_denied",
							Operation: op.Name,
							Message:   fmt.Sprintf("cannot send %s to caller's own session %q", op.Name, callerSession),
						}
					}
					if op.Name == "bot.orchestration.send" && callerWorker != "" && target == callerWorker {
						return &GuardError{
							Cause:     ErrRecursiveSelfPrompt,
							ErrorCode: "recursive_self_prompt_denied",
							Operation: op.Name,
							Message:   fmt.Sprintf("cannot send %s to caller's own worker %q", op.Name, callerWorker),
						}
					}
				}
			}
		}
	}

	if !op.CrossProjectGuard {
		return nil
	}
	if caller.CrossProjectApproved {
		return nil
	}

	callerProject := strings.TrimSpace(caller.ProjectID)
	callerWorkspace := strings.TrimSpace(caller.WorkspaceID)
	targetProject := firstStringArg(args, "project_id")
	targetWorkspace := firstStringArg(args, "target_workspace_id", "workspace_id")

	projectMismatch := callerProject != "" && targetProject != "" && targetProject != callerProject
	workspaceMismatch := callerWorkspace != "" && targetWorkspace != "" && targetWorkspace != callerWorkspace
	unboundExternal := caller.Preset == controlspec.PresetExternal && callerProject == "" && callerWorkspace == ""

	if projectMismatch || workspaceMismatch || unboundExternal {
		msg := "cross-project access requires explicit human confirmation"
		if unboundExternal {
			msg = "external client without bound project scope requires explicit human confirmation"
		}
		return &GuardError{
			Cause:                ErrCrossProjectConfirmationRequired,
			ErrorCode:            "cross_project_confirmation_required",
			ConfirmationRequired: true,
			Operation:            op.Name,
			CallerProjectID:      callerProject,
			CallerWorkspaceID:    callerWorkspace,
			TargetProjectID:      targetProject,
			TargetWorkspaceID:    targetWorkspace,
			Message:              msg,
		}
	}
	return nil
}

func isMessagingOp(opName string) bool {
	return opName == "chat.send" || opName == "bot.orchestration.send" || controlspec.IsBotCollabOp(opName)
}

func firstStringArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if raw, ok := args[k].(string); ok {
			if trimmed := strings.TrimSpace(raw); trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

func hasNonEmptyOrigin(h http.Header) bool {
	return len(h.Values("Origin")) > 0
}

func isLoopbackHost(rawHost string) bool {
	trimmed := strings.TrimSpace(rawHost)
	if trimmed == "" {
		return false
	}
	host := trimmed
	if strings.HasPrefix(trimmed, "[") {
		if h, p, err := net.SplitHostPort(trimmed); err == nil {
			if !validPortString(p) {
				return false
			}
			host = h
		} else if strings.HasSuffix(trimmed, "]") {
			host = strings.TrimSuffix(strings.TrimPrefix(trimmed, "["), "]")
		} else {
			return false
		}
	} else if strings.Contains(trimmed, ":") {
		h, p, err := net.SplitHostPort(trimmed)
		if err != nil || !validPortString(p) {
			return false
		}
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	return host == "127.0.0.1" || host == "::1"
}

func validPortString(port string) bool {
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}
