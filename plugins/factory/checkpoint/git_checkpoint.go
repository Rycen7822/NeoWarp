package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/internal/procutil"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Git trailer keys and branch prefix for idempotent factory stage checkpoints.
const (
	TrailerFactoryRun      = "Factory-Run"
	TrailerFactoryStageRun = "Factory-Stage-Run"
	TrailerFactoryAttempt  = "Factory-Attempt"
	RunBranchPrefix        = "factory/run/"
	defaultAuthorName      = "NeoWarp Factory"
	defaultAuthorEmail     = "factory@neowarp.local"
	defaultGitTimeout      = 60 * time.Second
	casPreviewMaxBytes     = 300
)

// DefaultExcludeGlobs lists build artifacts and dependency caches excluded from checkpoint commits.
var DefaultExcludeGlobs = []string{
	"node_modules/**",
	"target/**",
	".venv/**",
	"dist/**",
	".pnpm-store/**",
	".npm/**",
	".next/**",
	"__pycache__/**",
	"venv/**",
	".cache/**",
	".tox/**",
	".pytest_cache/**",
}

// ErrBridgeUnavailable signals RecordStageCheckpoint to fall back to direct local git execution.
var ErrBridgeUnavailable = errors.New("checkpoint: git bridge unavailable")

// GitBridge delegates Git checkpoint operations to a host or runner workspace service when present.
type GitBridge interface {
	CheckpointCommit(
		ctx context.Context,
		dir, message string,
		trailers map[string]string,
		excludeGlobs []string,
	) (commitSHA string, reused bool, err error)
	GitDiff(ctx context.Context, dir, baseRef string, maxBytes int) (string, error)
}

// GitCheckpointRequest describes a double-layer (Git + control.db) stage checkpoint.
type GitCheckpointRequest struct {
	BlueprintRunID    string
	StageRunID        string
	StageKey          string
	AttemptNum        int
	NextStageKey      string
	Outcome           string
	WorkspaceDir      string
	BaseRef           string
	EnsureRunBranch   bool
	ExcludeGlobs      []string
	OutputJSON        []byte
	ContextJSON       []byte
	FailureSignatures []string
	CostMicroCents    int64
	GitEnabled        bool
	Bridge            GitBridge
	CAS               *store.CASStore
	NowMS             int64
}

// GitCheckpointResult reports the persisted stage_checkpoints row and Git commit SHA.
type GitCheckpointResult struct {
	CheckpointID     string `json:"checkpoint_id"`
	CommitSHA        string `json:"commit_sha,omitempty"`
	Reused           bool   `json:"reused,omitempty"`
	DiffBlobSHA256   string `json:"diff_blob_sha256,omitempty"`
	OutputExternal   bool   `json:"output_external,omitempty"`
	ContextExternal  bool   `json:"context_external,omitempty"`
	FromEffectLedger bool   `json:"from_effect_ledger,omitempty"`
}

// RecordStageCheckpoint creates an idempotent Git trailer commit and persists stage_checkpoints.
func RecordStageCheckpoint(
	ctx context.Context,
	st *store.Store,
	req GitCheckpointRequest,
) (GitCheckpointResult, error) {
	if st == nil {
		return GitCheckpointResult{}, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if strings.TrimSpace(req.BlueprintRunID) == "" || strings.TrimSpace(req.StageRunID) == "" {
		return GitCheckpointResult{}, fmt.Errorf(
			"%w: blueprint_run_id and stage_run_id are required", store.ErrInvalidArgument,
		)
	}
	if req.AttemptNum < 1 {
		req.AttemptNum = 1
	}
	if strings.TrimSpace(req.Outcome) == "" {
		req.Outcome = "succeeded"
	}
	nowMS := req.NowMS
	if nowMS <= 0 {
		nowMS = model.NowMS()
	}

	opKey := OperationKey{
		BlueprintRunID: req.BlueprintRunID,
		StageRunID:     req.StageRunID,
		AttemptNum:     req.AttemptNum,
		EffectKind:     EffectGitCheckpoint,
	}
	existingRec, hit, err := CheckOrRecord(ctx, st, opKey, nowMS)
	if err != nil {
		return GitCheckpointResult{}, err
	}
	if hit && existingRec.Status == EffectCommitted && len(existingRec.Result) > 0 {
		var cached GitCheckpointResult
		if err := json.Unmarshal(existingRec.Result, &cached); err == nil && cached.CheckpointID != "" {
			cached.Reused = true
			cached.FromEffectLedger = true
			return cached, nil
		}
	}

	cas := req.CAS
	if cas == nil && st.DataDir() != "" {
		cas = store.NewCASStore(st.DataDir())
	}

	var (
		commitSHA      string
		reused         bool
		diffBlobSHA256 string
	)
	if req.GitEnabled && strings.TrimSpace(req.WorkspaceDir) != "" {
		commitSHA, reused, diffBlobSHA256, err = performGitCheckpoint(ctx, req, cas)
		if err != nil {
			_ = MarkFailed(ctx, st, opKey, err.Error(), model.NowMS())
			return GitCheckpointResult{}, err
		}
	}

	outputJSON, outExt, err := prepareCheckpointJSON(req.OutputJSON, "{}", cas)
	if err != nil {
		_ = MarkFailed(ctx, st, opKey, err.Error(), model.NowMS())
		return GitCheckpointResult{}, err
	}
	contextJSON, ctxExt, err := prepareCheckpointJSON(req.ContextJSON, "{}", cas)
	if err != nil {
		_ = MarkFailed(ctx, st, opKey, err.Error(), model.NowMS())
		return GitCheckpointResult{}, err
	}

	sigs := req.FailureSignatures
	if sigs == nil {
		sigs = []string{}
	}
	sigsBytes, err := json.Marshal(sigs)
	if err != nil {
		_ = MarkFailed(ctx, st, opKey, err.Error(), model.NowMS())
		return GitCheckpointResult{}, fmt.Errorf("marshal failure signatures: %w", err)
	}

	cpID := model.NewUUIDv7()
	err = st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_checkpoints (
			     id, blueprint_run_id, stage_run_id, next_stage_key, outcome,
			     output_jsonb, context_snapshot_jsonb, git_commit_sha, diff_blob_sha256,
			     failure_signatures_jsonb, cost_micro_cents, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, jsonb(?), jsonb(?), ?, ?, jsonb(?), ?, ?)`,
			cpID, req.BlueprintRunID, req.StageRunID, nullStr(req.NextStageKey), req.Outcome,
			outputJSON, contextJSON, nullStr(commitSHA), nullStr(diffBlobSHA256),
			string(sigsBytes), maxInt64(req.CostMicroCents, 0), nowMS,
		); err != nil {
			return fmt.Errorf("insert stage_checkpoints: %w", err)
		}
		if commitSHA != "" {
			if _, err := tx.ExecContext(
				wctx,
				`UPDATE stage_runs SET git_commit_sha = ?, updated_at_ms = ? WHERE id = ?`,
				commitSHA, nowMS, req.StageRunID,
			); err != nil {
				return fmt.Errorf("update stage_runs git_commit_sha: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		_ = MarkFailed(ctx, st, opKey, err.Error(), model.NowMS())
		return GitCheckpointResult{}, err
	}

	res := GitCheckpointResult{
		CheckpointID:    cpID,
		CommitSHA:       commitSHA,
		Reused:          reused,
		DiffBlobSHA256:  diffBlobSHA256,
		OutputExternal:  outExt,
		ContextExternal: ctxExt,
	}
	rawRes, _ := json.Marshal(res)
	if err := MarkCommitted(ctx, st, opKey, rawRes, nowMS); err != nil {
		return GitCheckpointResult{}, err
	}
	return res, nil
}

// RunBranchName returns the canonical Git branch name for a blueprint run.
func RunBranchName(blueprintRunID string) string {
	return RunBranchPrefix + strings.TrimSpace(blueprintRunID)
}

func performGitCheckpoint(
	ctx context.Context,
	req GitCheckpointRequest,
	cas *store.CASStore,
) (string, bool, string, error) {
	trailers := map[string]string{
		TrailerFactoryRun:      req.BlueprintRunID,
		TrailerFactoryStageRun: req.StageRunID,
		TrailerFactoryAttempt:  strconv.Itoa(req.AttemptNum),
	}
	stageName := strings.TrimSpace(req.StageKey)
	if stageName == "" {
		stageName = "stage"
	}
	subject := fmt.Sprintf("factory checkpoint: %s (%s)", stageName, req.Outcome)
	excludes := mergeExcludeGlobs(req.ExcludeGlobs)

	var (
		sha    string
		reused bool
		err    error
	)
	if req.Bridge != nil {
		sha, reused, err = req.Bridge.CheckpointCommit(ctx, req.WorkspaceDir, subject, trailers, excludes)
		if errors.Is(err, ErrBridgeUnavailable) {
			sha, reused, err = localGitCheckpointCommit(ctx, req, subject, trailers, excludes)
		}
	} else {
		sha, reused, err = localGitCheckpointCommit(ctx, req, subject, trailers, excludes)
	}
	if err != nil {
		return "", false, "", err
	}

	var diffSHA string
	if cas != nil {
		diffText := captureCheckpointDiff(ctx, req, sha)
		if len(diffText) > 0 {
			digest, putErr := cas.Put([]byte(diffText))
			if putErr != nil {
				return "", false, "", fmt.Errorf("store diff blob in cas: %w", putErr)
			}
			diffSHA = digest
		}
	}
	return sha, reused, diffSHA, nil
}

func localGitCheckpointCommit(
	ctx context.Context,
	req GitCheckpointRequest,
	subject string,
	trailers map[string]string,
	excludes []string,
) (string, bool, error) {
	dir := req.WorkspaceDir
	if req.EnsureRunBranch {
		branch := RunBranchName(req.BlueprintRunID)
		curBranch, _ := runGit(ctx, dir, "rev-parse", "--abbrev-ref", "HEAD")
		if strings.TrimSpace(curBranch) != branch {
			if _, err := runGit(ctx, dir, "checkout", "-B", branch); err != nil {
				return "", false, fmt.Errorf("ensure run branch %s: %w", branch, err)
			}
		}
	}

	excludePathspecs := buildExcludePathspecs(excludes)
	headSHA, headErr := runGit(ctx, dir, "rev-parse", "HEAD")
	headSHA = strings.TrimSpace(headSHA)
	if headErr == nil && headSHA != "" && len(trailers) > 0 {
		headMsg, msgErr := runGit(ctx, dir, "log", "-1", "--format=%B", "HEAD")
		if msgErr == nil && messageHasTrailers(headMsg, trailers) {
			return headSHA, true, nil
		}
	}

	addArgs := append([]string{"add", "-A", "--", "."}, excludePathspecs...)
	if _, err := runGit(ctx, dir, addArgs...); err != nil {
		return "", false, fmt.Errorf("git add for checkpoint: %w", err)
	}

	msg := formatCommitMessage(subject, trailers)
	if _, err := runGit(
		ctx, dir,
		"-c", "commit.gpgsign=false",
		"-c", "user.name="+defaultAuthorName,
		"-c", "user.email="+defaultAuthorEmail,
		"commit", "-q", "--allow-empty", "-m", msg,
	); err != nil {
		return "", false, fmt.Errorf("git commit checkpoint: %w", err)
	}

	sha, err := runGit(ctx, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", false, fmt.Errorf("git rev-parse HEAD after checkpoint: %w", err)
	}
	return strings.TrimSpace(sha), false, nil
}

func captureCheckpointDiff(ctx context.Context, req GitCheckpointRequest, sha string) string {
	baseRef := strings.TrimSpace(req.BaseRef)
	if req.Bridge != nil {
		if baseRef == "" && sha != "" {
			baseRef = sha + "~1"
		}
		if diff, err := req.Bridge.GitDiff(ctx, req.WorkspaceDir, baseRef, 0); err == nil {
			return diff
		} else if !errors.Is(err, ErrBridgeUnavailable) {
			return ""
		}
	}
	if baseRef != "" && sha != "" {
		if diff, err := runGit(ctx, req.WorkspaceDir, "diff", baseRef+".."+sha); err == nil {
			return diff
		}
	}
	if sha != "" {
		if diff, err := runGit(ctx, req.WorkspaceDir, "show", "--format=", sha); err == nil {
			return diff
		}
	}
	return ""
}

func formatCommitMessage(subject string, trailers map[string]string) string {
	keys := make([]string, 0, len(trailers))
	for k := range trailers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var b strings.Builder
	b.WriteString(strings.TrimSpace(subject))
	b.WriteString("\n\n")
	for _, k := range keys {
		b.WriteString(k)
		b.WriteString(": ")
		b.WriteString(trailers[k])
		b.WriteByte('\n')
	}
	return b.String()
}

func messageHasTrailers(msg string, want map[string]string) bool {
	if len(want) == 0 {
		return false
	}
	found := make(map[string]string, len(want))
	for _, line := range strings.Split(msg, "\n") {
		idx := strings.IndexByte(line, ':')
		if idx <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:idx])
		v := strings.TrimSpace(line[idx+1:])
		if _, ok := want[k]; ok {
			found[k] = v
		}
	}
	for k, v := range want {
		if found[k] != v {
			return false
		}
	}
	return true
}

func buildExcludePathspecs(excludes []string) []string {
	out := make([]string, 0, len(excludes)*2)
	for _, g := range excludes {
		out = append(out, ":(glob,exclude)"+g)
		if !strings.HasPrefix(g, "**/") {
			out = append(out, ":(glob,exclude)**/"+g)
		}
	}
	return out
}

func mergeExcludeGlobs(extra []string) []string {
	seen := make(map[string]struct{}, len(DefaultExcludeGlobs)+len(extra))
	out := make([]string, 0, len(DefaultExcludeGlobs)+len(extra))
	for _, list := range [][]string{DefaultExcludeGlobs, extra} {
		for _, item := range list {
			g := strings.TrimSpace(item)
			if g == "" {
				continue
			}
			if _, ok := seen[g]; ok {
				continue
			}
			seen[g] = struct{}{}
			out = append(out, g)
		}
	}
	return out
}

func prepareCheckpointJSON(raw []byte, fallback string, cas *store.CASStore) (string, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return fallback, false, nil
	}
	if !json.Valid(trimmed) {
		return "", false, fmt.Errorf("%w: invalid checkpoint json payload", store.ErrInvalidArgument)
	}
	if cas != nil && store.ShouldExternalize(trimmed) {
		digest, err := cas.Put(trimmed)
		if err != nil {
			return "", false, fmt.Errorf("externalize checkpoint payload to cas: %w", err)
		}
		preview := string(trimmed)
		if len(preview) > casPreviewMaxBytes {
			preview = preview[:casPreviewMaxBytes]
		}
		refBytes, err := json.Marshal(map[string]any{
			"$cas_sha256": digest,
			"bytes":       len(trimmed),
			"preview":     preview,
		})
		if err != nil {
			return "", false, err
		}
		return string(refBytes), true, nil
	}
	return string(trimmed), false, nil
}

func runGit(ctx context.Context, dir string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, defaultGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, "git", args...)
	cmd.Dir = dir
	procutil.HideWindow(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return "", fmt.Errorf("git %s: %s", strings.Join(args, " "), strings.TrimSpace(stderr.String()))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

func nullStr(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
