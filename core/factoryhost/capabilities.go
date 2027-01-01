package factoryhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/runtime/agenthost"
)

const (
	defaultGitDiffMaxBytes = 1 << 20
	maxGitDiffBytes        = 8 << 20
	defaultAgentRingCap    = 1024
)

var (
	ErrAgentBackendUnavailable = errors.New("factoryhost: agent backend unavailable")
	ErrAgentSessionNotFound    = errors.New("factoryhost: agent session not found")
	ErrSecretScopeForbidden    = errors.New("factoryhost: secret lookup forbidden for requested scope")
)

var defaultCheckpointExcludes = []string{
	"node_modules/**",
	"target/**",
	".venv/**",
	"dist/**",
}

// AgentSession abstracts a live host-side agent session backed by agenthost or adapters.
type AgentSession interface {
	SessionID() string
	Send(ctx context.Context, req adapters.PromptRequest) error
	Interrupt(ctx context.Context) error
	Close(ctx context.Context) error
	Detach() error
	LastSeq() uint64
	Alive() bool
	PID() int
}

// AgentBackend opens or reattaches live agent sessions and emits sequential events.
type AgentBackend interface {
	OpenOrReattach(
		ctx context.Context,
		params factoryv1.HostAgentOpenParams,
		emit func(ev factoryv1.HostAgentEventNotification),
	) (session AgentSession, reattached bool, err error)
}

// WorkspaceTarget binds a resolved workspace root to its git.Service and optional remote runner.
type WorkspaceTarget struct {
	Git    *wsgit.Service
	Host   workspace.Host
	Runner wsgit.RunnerExecutor
	Root   string
}

// WorkspaceResolver maps a repository or worktree path to its Local, WSL2, or SSH target.
type WorkspaceResolver interface {
	ResolveWorkspace(ctx context.Context, rawPath string) (WorkspaceTarget, error)
}

// SecretLookupFunc retrieves a scoped OS-sealed secret for explicitly permitted privileged scopes.
type SecretLookupFunc func(ctx context.Context, req factoryv1.HostSecretLookupParams) (factoryv1.HostSecretLookupResult, error)

// CapabilitiesOptions configures reverse-RPC capability bridges wired onto a Host.
type CapabilitiesOptions struct {
	Agent                   AgentBackend
	Workspace               WorkspaceResolver
	SecretLookup            SecretLookupFunc
	OnEvent                 func(pluginID string, event factoryv1.FactoryEventNotification)
	OnChannelPromptApproval ReverseCallHandler[factoryv1.HostChannelPromptApprovalParams, factoryv1.HostChannelPromptApprovalResult]
	OnBoardPublishSummary   ReverseCallHandler[factoryv1.HostBoardPublishSummaryParams, factoryv1.HostBoardPublishSummaryResult]
}

// CapabilitiesBridge serves plugin-to-host agent, workspace, and secret reverse-RPC requests.
type CapabilitiesBridge struct {
	host         *Host
	agent        AgentBackend
	workspace    WorkspaceResolver
	secretLookup SecretLookupFunc
	onEvent      func(pluginID string, event factoryv1.FactoryEventNotification)
	onPrompt     ReverseCallHandler[factoryv1.HostChannelPromptApprovalParams, factoryv1.HostChannelPromptApprovalResult]
	onBoard      ReverseCallHandler[factoryv1.HostBoardPublishSummaryParams, factoryv1.HostBoardPublishSummaryResult]

	mu       sync.Mutex
	sessions map[string]AgentSession
}

// NewCapabilitiesBridge constructs a reverse-RPC capability bridge bound to host.
func NewCapabilitiesBridge(host *Host, opts CapabilitiesOptions) *CapabilitiesBridge {
	return &CapabilitiesBridge{
		host:         host,
		agent:        opts.Agent,
		workspace:    opts.Workspace,
		secretLookup: opts.SecretLookup,
		onEvent:      opts.OnEvent,
		onPrompt:     opts.OnChannelPromptApproval,
		onBoard:      opts.OnBoardPublishSummary,
		sessions:     make(map[string]AgentSession),
	}
}

// ReverseHandlers returns typed ReverseHandlers ready to register on Host.SetReverseHandlers.
func (b *CapabilitiesBridge) ReverseHandlers() ReverseHandlers {
	return ReverseHandlers{
		OnEvent:                 b.onEvent,
		OnAgentOpen:             b.AgentOpenOrReattach,
		OnAgentSendTurn:         b.AgentSendTurn,
		OnAgentCancel:           b.AgentCancel,
		OnAgentStatus:           b.AgentStatus,
		OnWorkspacePrepare:      b.WorkspacePrepare,
		OnWorkspaceCleanup:      b.WorkspaceCleanup,
		OnWorkspaceGitStatus:    b.WorkspaceGitStatus,
		OnWorkspaceGitDiff:      b.WorkspaceGitDiff,
		OnWorkspaceCheckpoint:   b.WorkspaceCheckpoint,
		OnSecretLookup:          b.SecretLookup,
		OnChannelPromptApproval: b.onPrompt,
		OnBoardPublishSummary:   b.onBoard,
	}
}

// DetachAll detaches tracked agent sessions without terminating remote neowarp-agent processes.
func (b *CapabilitiesBridge) DetachAll() {
	if b == nil {
		return
	}
	b.mu.Lock()
	list := make([]AgentSession, 0, len(b.sessions))
	for _, s := range b.sessions {
		list = append(list, s)
	}
	clear(b.sessions)
	b.mu.Unlock()
	for _, s := range list {
		_ = s.Detach()
	}
}

// AgentOpenOrReattach opens or reattaches a live agent session and forwards host.agent.event notifications.
func (b *CapabilitiesBridge) AgentOpenOrReattach(
	ctx context.Context,
	pluginID string,
	params factoryv1.HostAgentOpenParams,
) (factoryv1.HostAgentOpenResult, error) {
	if b.agent == nil {
		return factoryv1.HostAgentOpenResult{}, ErrAgentBackendUnavailable
	}
	if strings.TrimSpace(params.WorkspaceDir) == "" {
		return factoryv1.HostAgentOpenResult{}, &jsonlrpc.RPCError{
			Code:    factoryv1.ErrCodeInvalidParams,
			Message: "workspace_dir is required",
		}
	}
	reqPeer := peerFromContext(ctx)
	emit := func(ev factoryv1.HostAgentEventNotification) {
		if reqPeer != nil {
			_ = reqPeer.Notify(factoryv1.NotificationHostAgentEvent, ev)
			return
		}
		if b.host != nil {
			_ = b.host.Notify(pluginID, factoryv1.NotificationHostAgentEvent, ev)
		}
	}
	sess, reattached, err := b.agent.OpenOrReattach(ctx, params, emit)
	if err != nil {
		return factoryv1.HostAgentOpenResult{}, err
	}
	sid := sess.SessionID()
	b.mu.Lock()
	b.sessions[sid] = sess
	b.mu.Unlock()
	return factoryv1.HostAgentOpenResult{
		SessionID:  sid,
		Reattached: reattached,
		LastSeq:    int64(sess.LastSeq()),
		PID:        sess.PID(),
	}, nil
}

// AgentSendTurn submits a prompt turn to an open or reattached host agent session.
func (b *CapabilitiesBridge) AgentSendTurn(
	ctx context.Context,
	_ string,
	params factoryv1.HostAgentSendTurnParams,
) (factoryv1.HostAgentSendTurnResult, error) {
	sid := strings.TrimSpace(params.SessionID)
	if sid == "" || strings.TrimSpace(params.Prompt) == "" {
		return factoryv1.HostAgentSendTurnResult{}, &jsonlrpc.RPCError{
			Code:    factoryv1.ErrCodeInvalidParams,
			Message: "session_id and prompt are required",
		}
	}
	b.mu.Lock()
	sess := b.sessions[sid]
	b.mu.Unlock()
	if sess == nil {
		return factoryv1.HostAgentSendTurnResult{}, &jsonlrpc.RPCError{
			Code:    factoryv1.ErrCodeNotFound,
			Message: ErrAgentSessionNotFound.Error() + ": " + sid,
		}
	}
	prompt := params.Prompt
	if sp := strings.TrimSpace(params.SystemPrompt); sp != "" {
		prompt = sp + "\n\n" + prompt
	}
	if err := sess.Send(ctx, adapters.PromptRequest{Text: prompt}); err != nil {
		return factoryv1.HostAgentSendTurnResult{}, err
	}
	return factoryv1.HostAgentSendTurnResult{
		TurnID:   newShortToken("turn"),
		Accepted: true,
	}, nil
}

// AgentCancel interrupts (or closes on terminal stop reasons) an active host agent session.
func (b *CapabilitiesBridge) AgentCancel(
	ctx context.Context,
	_ string,
	params factoryv1.HostAgentCancelParams,
) (factoryv1.HostAgentCancelResult, error) {
	sid := strings.TrimSpace(params.SessionID)
	if sid == "" {
		return factoryv1.HostAgentCancelResult{}, &jsonlrpc.RPCError{
			Code:    factoryv1.ErrCodeInvalidParams,
			Message: "session_id is required",
		}
	}
	b.mu.Lock()
	sess := b.sessions[sid]
	b.mu.Unlock()
	if sess == nil {
		return factoryv1.HostAgentCancelResult{OK: true, Stopped: true}, nil
	}
	reason := strings.ToLower(strings.TrimSpace(params.Reason))
	var err error
	if reason == "emergency_stop" || reason == "destroy" || reason == "terminate" || reason == "close" {
		err = sess.Close(ctx)
		b.mu.Lock()
		if b.sessions[sid] == sess {
			delete(b.sessions, sid)
		}
		b.mu.Unlock()
	} else {
		err = sess.Interrupt(ctx)
	}
	if err != nil {
		return factoryv1.HostAgentCancelResult{}, err
	}
	return factoryv1.HostAgentCancelResult{OK: true, Stopped: !sess.Alive() || reason == "emergency_stop"}, nil
}

// AgentStatus reports liveness, sequence cursor, and PID of a tracked host agent session.
func (b *CapabilitiesBridge) AgentStatus(
	_ context.Context,
	_ string,
	params factoryv1.HostAgentStatusParams,
) (factoryv1.HostAgentStatusResult, error) {
	sid := strings.TrimSpace(params.SessionID)
	b.mu.Lock()
	sess := b.sessions[sid]
	b.mu.Unlock()
	if sess == nil {
		return factoryv1.HostAgentStatusResult{SessionID: sid, Alive: false, State: "not_found"}, nil
	}
	alive := sess.Alive()
	state := "stopped"
	if alive {
		state = "running"
	}
	return factoryv1.HostAgentStatusResult{
		SessionID: sid,
		Alive:     alive,
		State:     state,
		LastSeq:   int64(sess.LastSeq()),
		PID:       sess.PID(),
	}, nil
}

// WorkspacePrepare creates or reuses an isolated git worktree via the resolved host git service.
func (b *CapabilitiesBridge) WorkspacePrepare(
	ctx context.Context,
	_ string,
	params factoryv1.HostWorkspacePrepareParams,
) (factoryv1.HostWorkspacePrepareResult, error) {
	target, err := b.resolveTarget(ctx, params.RepoDir)
	if err != nil {
		return factoryv1.HostWorkspacePrepareResult{}, err
	}
	repoRoot, err := target.Git.ResolveRepoRoot(ctx, target.Root)
	if err != nil {
		return factoryv1.HostWorkspacePrepareResult{}, err
	}
	branch := strings.TrimSpace(params.Branch)
	baseRef := strings.TrimSpace(params.BaseRef)
	if branch != "" {
		if err := wsgit.ValidateRef(branch); err != nil {
			return factoryv1.HostWorkspacePrepareResult{}, err
		}
	}
	if baseRef != "" {
		if err := wsgit.ValidateRef(baseRef); err != nil {
			return factoryv1.HostWorkspacePrepareResult{}, err
		}
	}
	if strings.EqualFold(strings.TrimSpace(params.Isolation), "readonly_shared") {
		headSHA, _ := runGitRevParseHead(ctx, target, repoRoot)
		return factoryv1.HostWorkspacePrepareResult{
			WorktreeDir: repoRoot,
			Branch:      branch,
			HeadSHA:     headSHA,
		}, nil
	}

	wtDir, err := resolveWorktreeTargetPath(target.Host, repoRoot, params.WorktreeDir, branch)
	if err != nil {
		return factoryv1.HostWorkspacePrepareResult{}, err
	}
	if target.Host.Kind == workspace.HostLocal {
		if err := os.MkdirAll(filepath.Dir(wtDir), 0o755); err != nil {
			return factoryv1.HostWorkspacePrepareResult{}, err
		}
	}

	if existing, err := target.Git.ListWorktrees(ctx, repoRoot); err == nil {
		for _, wt := range existing {
			if sameWorkspacePath(target.Host, wt.Path, wtDir) {
				headSHA, _ := runGitRevParseHead(ctx, target, wtDir)
				return factoryv1.HostWorkspacePrepareResult{
					WorktreeDir: wt.Path,
					Branch:      wt.Branch,
					HeadSHA:     headSHA,
				}, nil
			}
		}
	}

	createBranch := branch != ""
	if createBranch {
		ref := "refs/heads/" + branch
		if res, cerr := runWorkspaceGit(ctx, target, repoRoot, 4096, "show-ref", "--verify", "--quiet", ref); cerr == nil && res.ExitCode == 0 {
			createBranch = false
		}
	}
	info, err := target.Git.AddWorktree(ctx, repoRoot, wsgit.AddWorktreeOptions{
		Path:         wtDir,
		Branch:       branch,
		BaseRef:      baseRef,
		CreateBranch: createBranch,
	})
	if err != nil {
		return factoryv1.HostWorkspacePrepareResult{}, err
	}
	headSHA, _ := runGitRevParseHead(ctx, target, info.Path)
	return factoryv1.HostWorkspacePrepareResult{
		WorktreeDir: info.Path,
		Branch:      info.Branch,
		HeadSHA:     headSHA,
	}, nil
}

// WorkspaceCleanup removes a previously prepared factory worktree.
func (b *CapabilitiesBridge) WorkspaceCleanup(
	ctx context.Context,
	_ string,
	params factoryv1.HostWorkspaceCleanupParams,
) (factoryv1.HostWorkspaceCleanupResult, error) {
	target, err := b.resolveTarget(ctx, params.RepoDir)
	if err != nil {
		return factoryv1.HostWorkspaceCleanupResult{}, err
	}
	repoRoot, err := target.Git.ResolveRepoRoot(ctx, target.Root)
	if err != nil {
		return factoryv1.HostWorkspaceCleanupResult{}, err
	}
	wtDir, err := sanitizeWorkspacePath(target.Host, params.WorktreeDir, "worktree_dir")
	if err != nil {
		return factoryv1.HostWorkspaceCleanupResult{}, err
	}
	if sameWorkspacePath(target.Host, repoRoot, wtDir) {
		return factoryv1.HostWorkspaceCleanupResult{}, &jsonlrpc.RPCError{
			Code:    factoryv1.ErrCodeInvalidParams,
			Message: "refusing to remove main repository root",
		}
	}
	if err := target.Git.RemoveWorktree(ctx, repoRoot, wtDir, params.Force); err != nil {
		return factoryv1.HostWorkspaceCleanupResult{}, err
	}
	return factoryv1.HostWorkspaceCleanupResult{OK: true}, nil
}

// WorkspaceGitStatus returns cleanliness, HEAD commit SHA, and porcelain status for Dir.
func (b *CapabilitiesBridge) WorkspaceGitStatus(
	ctx context.Context,
	_ string,
	params factoryv1.HostWorkspaceGitStatusParams,
) (factoryv1.HostWorkspaceGitStatusResult, error) {
	target, err := b.resolveTarget(ctx, params.Dir)
	if err != nil {
		return factoryv1.HostWorkspaceGitStatusResult{}, err
	}
	res, err := runWorkspaceGit(ctx, target, target.Root, 256<<10, "status", "--porcelain=v1")
	if err != nil {
		return factoryv1.HostWorkspaceGitStatusResult{}, err
	}
	if res.ExitCode != 0 {
		return factoryv1.HostWorkspaceGitStatusResult{}, gitCmdError("status", res)
	}
	porcelain := string(res.Stdout)
	headSHA, _ := runGitRevParseHead(ctx, target, target.Root)
	return factoryv1.HostWorkspaceGitStatusResult{
		Clean:     strings.TrimSpace(porcelain) == "",
		HeadSHA:   headSHA,
		Porcelain: porcelain,
	}, nil
}

// WorkspaceGitDiff returns a bounded unified diff for Dir against BaseRef or HEAD.
func (b *CapabilitiesBridge) WorkspaceGitDiff(
	ctx context.Context,
	_ string,
	params factoryv1.HostWorkspaceGitDiffParams,
) (factoryv1.HostWorkspaceGitDiffResult, error) {
	target, err := b.resolveTarget(ctx, params.Dir)
	if err != nil {
		return factoryv1.HostWorkspaceGitDiffResult{}, err
	}
	maxBytes := params.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultGitDiffMaxBytes
	}
	if maxBytes > maxGitDiffBytes {
		maxBytes = maxGitDiffBytes
	}
	args := []string{"diff", "--no-color"}
	if base := strings.TrimSpace(params.BaseRef); base != "" {
		if err := wsgit.ValidateRef(base); err != nil {
			return factoryv1.HostWorkspaceGitDiffResult{}, err
		}
		args = append(args, base)
	} else if _, err := runGitRevParseHead(ctx, target, target.Root); err == nil {
		args = append(args, "HEAD")
	}
	res, err := runWorkspaceGit(ctx, target, target.Root, maxBytes, args...)
	if err != nil {
		return factoryv1.HostWorkspaceGitDiffResult{}, err
	}
	if res.ExitCode != 0 && !res.Truncated {
		return factoryv1.HostWorkspaceGitDiffResult{}, gitCmdError("diff", res)
	}
	return factoryv1.HostWorkspaceGitDiffResult{
		Diff:      string(res.Stdout),
		Truncated: res.Truncated,
	}, nil
}

// WorkspaceCheckpoint creates an idempotent unsigned git trailer checkpoint commit excluding build directories.
func (b *CapabilitiesBridge) WorkspaceCheckpoint(
	ctx context.Context,
	_ string,
	params factoryv1.HostWorkspaceCheckpointParams,
) (factoryv1.HostWorkspaceCheckpointResult, error) {
	target, err := b.resolveTarget(ctx, params.Dir)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	if target.Host.Kind == workspace.HostLocal {
		unlock := pathguard.LockPath(target.Root)
		defer unlock()
	}

	trailerLines, err := formatCheckpointTrailers(params.Trailers)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	headSHA, hasHead := runGitRevParseHead(ctx, target, target.Root)
	if hasHead == nil && headSHA != "" && len(trailerLines) > 0 {
		logRes, logErr := runWorkspaceGit(ctx, target, target.Root, 64<<10, "log", "-1", "--format=%B", "HEAD")
		if logErr == nil && logRes.ExitCode == 0 && commitMessageHasTrailers(string(logRes.Stdout), trailerLines) {
			return factoryv1.HostWorkspaceCheckpointResult{CommitSHA: headSHA, Reused: true}, nil
		}
	}
	statusRes, err := runWorkspaceGit(ctx, target, target.Root, 256<<10, "status", "--porcelain=v1")
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	if statusRes.ExitCode != 0 {
		return factoryv1.HostWorkspaceCheckpointResult{}, gitCmdError("status", statusRes)
	}
	if strings.TrimSpace(string(statusRes.Stdout)) == "" && hasHead == nil && headSHA != "" {
		return factoryv1.HostWorkspaceCheckpointResult{CommitSHA: headSHA, Reused: true}, nil
	}

	excludes, err := buildCheckpointExcludes(params.ExcludeGlobs)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	addArgs := append([]string{"add", "-A", "--", "."}, excludes...)
	addRes, err := runWorkspaceGit(ctx, target, target.Root, 64<<10, addArgs...)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	if addRes.ExitCode != 0 {
		return factoryv1.HostWorkspaceCheckpointResult{}, gitCmdError("add", addRes)
	}

	stagedRes, err := runWorkspaceGit(ctx, target, target.Root, 4096, "diff", "--cached", "--quiet")
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	if stagedRes.ExitCode == 0 && hasHead == nil && headSHA != "" {
		return factoryv1.HostWorkspaceCheckpointResult{CommitSHA: headSHA, Reused: true}, nil
	}

	msg := strings.TrimSpace(params.Message)
	if msg == "" {
		msg = "factory: stage checkpoint"
	}
	if len(trailerLines) > 0 {
		msg = msg + "\n\n" + strings.Join(trailerLines, "\n")
	}

	commitArgs := []string{"-c", "commit.gpgsign=false", "-c", "tag.gpgsign=false"}
	if !gitConfigPresent(ctx, target, target.Root, "user.name") {
		commitArgs = append(commitArgs, "-c", "user.name=NeoWarp Factory")
	}
	if !gitConfigPresent(ctx, target, target.Root, "user.email") {
		commitArgs = append(commitArgs, "-c", "user.email=factory@neowarp.local")
	}
	commitArgs = append(commitArgs, "commit", "--no-verify", "-m", msg)
	commitRes, err := runWorkspaceGit(ctx, target, target.Root, 64<<10, commitArgs...)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	if commitRes.ExitCode != 0 {
		return factoryv1.HostWorkspaceCheckpointResult{}, gitCmdError("commit", commitRes)
	}
	newSHA, err := runGitRevParseHead(ctx, target, target.Root)
	if err != nil {
		return factoryv1.HostWorkspaceCheckpointResult{}, err
	}
	return factoryv1.HostWorkspaceCheckpointResult{CommitSHA: newSHA, Reused: false}, nil
}

// SecretLookup enforces fail-closed scope isolation and blocks Coding/Review secret access with 403.
func (b *CapabilitiesBridge) SecretLookup(
	ctx context.Context,
	_ string,
	params factoryv1.HostSecretLookupParams,
) (factoryv1.HostSecretLookupResult, error) {
	scope := strings.ToLower(strings.TrimSpace(params.Scope))
	purpose := strings.ToLower(strings.TrimSpace(params.Purpose))
	key := strings.TrimSpace(params.Key)
	if scope == "" || key == "" {
		return factoryv1.HostSecretLookupResult{}, newSecretForbidden("scope and key are required")
	}
	if isForbiddenSecretScope(scope) || isForbiddenSecretScope(purpose) {
		return factoryv1.HostSecretLookupResult{}, newSecretForbidden(
			fmt.Sprintf("scope %q / purpose %q is prohibited", params.Scope, params.Purpose),
		)
	}
	if !isPrivilegedSecretScope(scope) {
		return factoryv1.HostSecretLookupResult{}, newSecretForbidden(
			fmt.Sprintf("scope %q is not an allowlisted privileged publish or runner scope", params.Scope),
		)
	}
	if b.secretLookup == nil {
		return factoryv1.HostSecretLookupResult{}, newSecretForbidden("host secret lookup is not enabled")
	}
	return b.secretLookup(ctx, params)
}

func newSecretForbidden(detail string) error {
	msg := ErrSecretScopeForbidden.Error()
	if detail != "" {
		msg = msg + ": " + detail
	}
	return &forbiddenError{
		rpc: &jsonlrpc.RPCError{Code: factoryv1.ErrCodeForbidden, Message: msg},
		err: ErrSecretScopeForbidden,
	}
}

func isForbiddenSecretScope(s string) bool {
	if s == "" {
		return false
	}
	for _, banned := range []string{"coding", "review", "worker", "stage", "agent", "readonly", "read_only"} {
		if strings.Contains(s, banned) {
			return true
		}
	}
	return false
}

func isPrivilegedSecretScope(scope string) bool {
	switch scope {
	case "publish", "safe_output", "safe_outputs", "safe_output_publish",
		"runner", "runner_lookup_secret", "github_publish", "git_publish":
		return true
	default:
		return false
	}
}

func (b *CapabilitiesBridge) resolveTarget(ctx context.Context, rawPath string) (WorkspaceTarget, error) {
	if b.workspace != nil {
		target, err := b.workspace.ResolveWorkspace(ctx, rawPath)
		if err != nil {
			return WorkspaceTarget{}, err
		}
		if target.Git == nil {
			target.Git = wsgit.NewLocalService()
		}
		if target.Host.Kind == "" {
			target.Host = target.Git.Host()
		}
		return target, nil
	}
	resolved, err := pathguard.ResolveRootDir(rawPath, "workspace")
	if err != nil {
		return WorkspaceTarget{}, err
	}
	localGit := wsgit.NewLocalService()
	return WorkspaceTarget{
		Git:  localGit,
		Host: localGit.Host(),
		Root: resolved,
	}, nil
}

func resolveWorktreeTargetPath(host workspace.Host, repoRoot, requested, branch string) (string, error) {
	trimmed := strings.TrimSpace(requested)
	if trimmed != "" {
		return sanitizeWorkspacePath(host, trimmed, "worktree_dir")
	}
	sum := sha256.Sum256([]byte(repoRoot + "\x00" + branch))
	leaf := "factory-wt-" + hex.EncodeToString(sum[:6])
	if host.Kind == workspace.HostLocal {
		return filepath.Join(filepath.Dir(repoRoot), leaf), nil
	}
	return path.Join(path.Dir(repoRoot), leaf), nil
}

func sanitizeWorkspacePath(host workspace.Host, raw, label string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") || strings.HasPrefix(trimmed, "-") {
		return "", fmt.Errorf("%w: invalid %s %q", pathguard.ErrInvalidRoot, label, raw)
	}
	norm := strings.ReplaceAll(trimmed, `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: %s %q contains traversal", pathguard.ErrTraversal, label, raw)
		}
	}
	if host.Kind != workspace.HostLocal {
		if err := wsgit.ValidateRoot(host, trimmed); err != nil {
			return "", err
		}
		return path.Clean(trimmed), nil
	}
	if !filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("%w: %s %q must be absolute", pathguard.ErrInvalidRoot, label, raw)
	}
	absPath, err := filepath.Abs(trimmed)
	if err != nil {
		return "", err
	}
	if info, lerr := os.Lstat(absPath); lerr == nil && pathguard.IsSymlinkOrReparsePoint(info) {
		return "", fmt.Errorf("%w: %s %q must not be a symlink", pathguard.ErrTraversal, label, raw)
	}
	return filepath.Clean(absPath), nil
}

func sameWorkspacePath(host workspace.Host, a, b string) bool {
	if host.Kind == workspace.HostLocal {
		ca := filepath.Clean(pathguard.StripWinExtendedPrefix(a))
		cb := filepath.Clean(pathguard.StripWinExtendedPrefix(b))
		if filepath.Separator == '\\' {
			return strings.EqualFold(ca, cb)
		}
		return ca == cb
	}
	return path.Clean(a) == path.Clean(b)
}

func formatCheckpointTrailers(trailers map[string]string) ([]string, error) {
	if len(trailers) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(trailers))
	for k := range trailers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		ck := strings.TrimSpace(k)
		cv := strings.TrimSpace(trailers[k])
		if ck == "" || strings.ContainsAny(ck, ":\x00\r\n") || strings.ContainsAny(cv, "\x00\r\n") {
			return nil, &jsonlrpc.RPCError{
				Code:    factoryv1.ErrCodeInvalidParams,
				Message: fmt.Sprintf("invalid git trailer %q", k),
			}
		}
		lines = append(lines, ck+": "+cv)
	}
	return lines, nil
}

func commitMessageHasTrailers(msg string, trailers []string) bool {
	if len(trailers) == 0 {
		return false
	}
	lines := make(map[string]struct{})
	for _, raw := range strings.Split(strings.ReplaceAll(msg, "\r\n", "\n"), "\n") {
		if line := strings.TrimSpace(raw); line != "" {
			lines[line] = struct{}{}
		}
	}
	for _, want := range trailers {
		if _, ok := lines[want]; !ok {
			return false
		}
	}
	return true
}

func buildCheckpointExcludes(extra []string) ([]string, error) {
	seen := make(map[string]struct{}, (len(defaultCheckpointExcludes)+len(extra))*2)
	out := make([]string, 0, (len(defaultCheckpointExcludes)+len(extra))*2)
	appendSpec := func(glob string) {
		spec := ":(glob,exclude)" + glob
		if _, dup := seen[spec]; dup {
			return
		}
		seen[spec] = struct{}{}
		out = append(out, spec)
	}
	addPattern := func(raw string) error {
		p := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
		if p == "" {
			return nil
		}
		if strings.ContainsAny(p, "\x00\r\n") || strings.HasPrefix(p, "-") {
			return &jsonlrpc.RPCError{
				Code:    factoryv1.ErrCodeInvalidParams,
				Message: fmt.Sprintf("invalid exclude glob %q", raw),
			}
		}
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimSuffix(p, "/")
		if p == "" {
			return nil
		}
		appendSpec(p)
		if !strings.HasPrefix(p, "**/") {
			appendSpec("**/" + p)
		}
		if !strings.ContainsAny(p, "*?[") {
			appendSpec(p + "/**")
			if !strings.HasPrefix(p, "**/") {
				appendSpec("**/" + p + "/**")
			}
		}
		return nil
	}
	for _, p := range defaultCheckpointExcludes {
		_ = addPattern(p)
	}
	for _, p := range extra {
		if err := addPattern(p); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func gitConfigPresent(ctx context.Context, target WorkspaceTarget, dir, key string) bool {
	res, err := runWorkspaceGit(ctx, target, dir, 1024, "config", "--get", key)
	return err == nil && res.ExitCode == 0 && strings.TrimSpace(string(res.Stdout)) != ""
}

func runGitRevParseHead(ctx context.Context, target WorkspaceTarget, dir string) (string, error) {
	res, err := runWorkspaceGit(ctx, target, dir, 1024, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	if res.ExitCode != 0 {
		return "", gitCmdError("rev-parse HEAD", res)
	}
	return strings.TrimSpace(string(res.Stdout)), nil
}

func runWorkspaceGit(
	ctx context.Context,
	target WorkspaceTarget,
	dir string,
	maxBytes int,
	args ...string,
) (wsgit.ExecResult, error) {
	argv := make([]string, 0, len(args)+4)
	argv = append(argv, "git", "--no-optional-locks", "-c", "core.quotepath=false")
	argv = append(argv, args...)
	env := []string{"GIT_OPTIONAL_LOCKS=0", "LC_ALL=C"}
	if target.Host.Kind != workspace.HostLocal {
		if target.Runner == nil {
			return wsgit.ExecResult{}, wsgit.ErrRunnerRequired
		}
		return target.Runner.Exec(ctx, wsgit.ExecRequest{
			Host:     target.Host,
			Root:     dir,
			Argv:     argv,
			Env:      env,
			MaxBytes: maxBytes,
		})
	}
	return execLocalGit(ctx, dir, argv, env, maxBytes)
}

func execLocalGit(ctx context.Context, dir string, argv, env []string, maxBytes int) (wsgit.ExecResult, error) {
	if maxBytes <= 0 {
		maxBytes = defaultGitDiffMaxBytes
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, argv[0], argv[1:]...)
	procutil.HideWindow(cmd)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)

	var stdout boundedPipe
	stdout.limit = maxBytes
	stdout.onTruncate = cancel
	var stderr boundedPipe
	stderr.limit = 64 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	res := wsgit.ExecResult{
		Stdout:    stdout.buf.Bytes(),
		Stderr:    stderr.buf.Bytes(),
		Truncated: stdout.truncated,
	}
	if stdout.truncated {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

type boundedPipe struct {
	buf        bytes.Buffer
	limit      int
	truncated  bool
	onTruncate func()
}

func (b *boundedPipe) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if len(p) <= rem {
		return b.buf.Write(p)
	}
	if rem > 0 {
		_, _ = b.buf.Write(p[:rem])
	}
	if !b.truncated {
		b.truncated = true
		if b.onTruncate != nil {
			b.onTruncate()
		}
	}
	return len(p), nil
}

func gitCmdError(op string, res wsgit.ExecResult) error {
	detail := strings.TrimSpace(string(res.Stderr))
	if detail == "" {
		detail = fmt.Sprintf("exit code %d", res.ExitCode)
	}
	return fmt.Errorf("factoryhost: git %s failed: %s", op, detail)
}

func newShortToken(prefix string) string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "-" + hex.EncodeToString(raw[:])
}

func toHostAgentEvent(sessionID string, seq int64, ev adapters.SessionEvent) factoryv1.HostAgentEventNotification {
	raw, _ := json.Marshal(ev)
	text := ev.Delta
	if text == "" {
		text = ev.Detail
	}
	return factoryv1.HostAgentEventNotification{
		SessionID:   sessionID,
		Seq:         seq,
		Kind:        string(ev.Kind),
		Text:        text,
		Payload:     raw,
		TimestampMs: time.Now().UnixMilli(),
	}
}

// AgentHostBackend adapts runtime/agenthost.Manager to AgentBackend with hot-swap detach support.
type AgentHostBackend struct {
	mgr *agenthost.Manager
}

// NewAgentHostBackend returns an AgentBackend backed by an out-of-process neowarp-agent Manager.
func NewAgentHostBackend(mgr *agenthost.Manager) *AgentHostBackend {
	return &AgentHostBackend{mgr: mgr}
}

// OpenOrReattach delegates session open/reattach with AfterSeq replay to agenthost.Manager.
func (b *AgentHostBackend) OpenOrReattach(
	ctx context.Context,
	params factoryv1.HostAgentOpenParams,
	emit func(ev factoryv1.HostAgentEventNotification),
) (AgentSession, bool, error) {
	if b == nil || b.mgr == nil {
		return nil, false, ErrAgentBackendUnavailable
	}
	sessionKey := strings.TrimSpace(params.SessionID)
	if sessionKey == "" {
		sessionKey = newShortToken("fac-sess")
	}
	var cursor atomic.Int64
	if params.AfterSeq > 0 {
		cursor.Store(params.AfterSeq)
	}
	var readOnly adapters.ReadOnlyMode
	if params.ReadOnly {
		readOnly = adapters.ReadOnlyLookAround
	}
	modelName := normalizeAgentModelParam(params.Model)
	rs, res, reused, err := b.mgr.OpenOrReattach(ctx, agenthost.OpenOrReattachParams{
		SessionKey: sessionKey,
		Provider:   strings.TrimSpace(params.Harness),
		Config: adapters.SessionConfig{
			CWD:            params.WorkspaceDir,
			Model:          modelName,
			Env:            params.Env,
			ReadOnlyMode:   readOnly,
			PermissionMode: adapters.PermissionAcceptEdits,
		},
		AfterSeq: uint64(max(params.AfterSeq, 0)),
		Hooks: agenthost.SessionHooks{
			OnEvent: func(ev adapters.SessionEvent) {
				seq := cursor.Add(1)
				if emit != nil {
					emit(toHostAgentEvent(sessionKey, seq, ev))
				}
			},
		},
	})
	if err != nil {
		return nil, false, err
	}
	if len(res.Events) == 0 {
		for {
			cur := cursor.Load()
			if int64(res.LastSeq) <= cur {
				break
			}
			if cursor.CompareAndSwap(cur, int64(res.LastSeq)) {
				break
			}
		}
	}
	return &remoteAgentSession{id: sessionKey, rs: rs, alive: true}, reused, nil
}

type remoteAgentSession struct {
	id    string
	rs    *agenthost.RemoteSession
	mu    sync.Mutex
	alive bool
}

func (s *remoteAgentSession) SessionID() string { return s.id }

func (s *remoteAgentSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	return s.rs.Send(ctx, req)
}

func (s *remoteAgentSession) Interrupt(ctx context.Context) error { return s.rs.Interrupt(ctx) }

func (s *remoteAgentSession) Close(ctx context.Context) error {
	s.mu.Lock()
	s.alive = false
	s.mu.Unlock()
	return s.rs.Close(ctx)
}

func (s *remoteAgentSession) Detach() error { return s.rs.Detach() }

func (s *remoteAgentSession) LastSeq() uint64 { return s.rs.LastSeq() }

func (s *remoteAgentSession) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive
}

func (s *remoteAgentSession) PID() int { return 0 }

// AdapterFactoryBackend adapts a local adapters.Adapter factory with ring-buffered AfterSeq replay.
type AdapterFactoryBackend struct {
	factory func(providerKind string) (adapters.Adapter, error)

	mu       sync.Mutex
	sessions map[string]*bufferedAdapterSession
}

// NewAdapterFactoryBackend returns an AgentBackend backed by factory with lossless AfterSeq replay.
func NewAdapterFactoryBackend(factory func(providerKind string) (adapters.Adapter, error)) *AdapterFactoryBackend {
	return &AdapterFactoryBackend{
		factory:  factory,
		sessions: make(map[string]*bufferedAdapterSession),
	}
}

// OpenOrReattach opens a new adapter session or reattaches to a live session replaying events > AfterSeq.
func (b *AdapterFactoryBackend) OpenOrReattach(
	ctx context.Context,
	params factoryv1.HostAgentOpenParams,
	emit func(ev factoryv1.HostAgentEventNotification),
) (AgentSession, bool, error) {
	if b == nil || b.factory == nil {
		return nil, false, ErrAgentBackendUnavailable
	}
	sid := strings.TrimSpace(params.SessionID)
	if sid == "" {
		sid = newShortToken("fac-sess")
	}

	b.mu.Lock()
	existing := b.sessions[sid]
	b.mu.Unlock()
	if existing != nil && existing.Alive() {
		existing.reattach(params.AfterSeq, emit)
		return existing, true, nil
	}

	provider := strings.TrimSpace(params.Harness)
	adapter, err := b.factory(provider)
	if err != nil {
		return nil, false, err
	}
	sess := &bufferedAdapterSession{
		id:      sid,
		emit:    emit,
		alive:   true,
		ringCap: defaultAgentRingCap,
	}
	var readOnly adapters.ReadOnlyMode
	if params.ReadOnly {
		readOnly = adapters.ReadOnlyLookAround
	}
	live, err := adapter.Open(ctx, adapters.SessionConfig{
		CWD:            params.WorkspaceDir,
		Model:          normalizeAgentModelParam(params.Model),
		Env:            params.Env,
		ReadOnlyMode:   readOnly,
		PermissionMode: adapters.PermissionAcceptEdits,
		SessionID:      sid,
		OnEvent: func(ev adapters.SessionEvent) {
			sess.recordAndEmit(ev)
		},
	})
	if err != nil {
		return nil, false, err
	}
	sess.live = live
	b.mu.Lock()
	b.sessions[sid] = sess
	b.mu.Unlock()
	return sess, false, nil
}

type bufferedAdapterSession struct {
	id      string
	live    adapters.LiveSession
	ringCap int

	emitMu  sync.Mutex
	mu      sync.Mutex
	alive   bool
	lastSeq int64
	ring    []factoryv1.HostAgentEventNotification
	emit    func(ev factoryv1.HostAgentEventNotification)
}

func (s *bufferedAdapterSession) recordAndEmit(ev adapters.SessionEvent) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()

	s.mu.Lock()
	s.lastSeq++
	note := toHostAgentEvent(s.id, s.lastSeq, ev)
	s.ring = append(s.ring, note)
	if len(s.ring) > s.ringCap {
		s.ring = s.ring[len(s.ring)-s.ringCap:]
	}
	if ev.Kind == adapters.EventSessionLost {
		s.alive = false
	}
	emit := s.emit
	s.mu.Unlock()
	if emit != nil {
		emit(note)
	}
}

func (s *bufferedAdapterSession) reattach(afterSeq int64, emit func(ev factoryv1.HostAgentEventNotification)) {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()

	s.mu.Lock()
	s.emit = emit
	var replay []factoryv1.HostAgentEventNotification
	for _, ev := range s.ring {
		if ev.Seq > afterSeq {
			replay = append(replay, ev)
		}
	}
	s.mu.Unlock()
	if emit != nil {
		for _, ev := range replay {
			emit(ev)
		}
	}
}

func (s *bufferedAdapterSession) SessionID() string { return s.id }

func (s *bufferedAdapterSession) Send(ctx context.Context, req adapters.PromptRequest) error {
	return s.live.Send(ctx, req)
}

func (s *bufferedAdapterSession) Interrupt(ctx context.Context) error { return s.live.Interrupt(ctx) }

func (s *bufferedAdapterSession) Close(ctx context.Context) error {
	s.mu.Lock()
	s.alive = false
	s.emit = nil
	s.mu.Unlock()
	return s.live.Close(ctx)
}

func (s *bufferedAdapterSession) Detach() error {
	s.mu.Lock()
	s.emit = nil
	s.mu.Unlock()
	return nil
}

func (s *bufferedAdapterSession) LastSeq() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return uint64(max(s.lastSeq, 0))
}

func (s *bufferedAdapterSession) Alive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.alive
}

func normalizeAgentModelParam(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.EqualFold(trimmed, "default") {
		return ""
	}
	return trimmed
}

func (s *bufferedAdapterSession) PID() int { return 0 }
