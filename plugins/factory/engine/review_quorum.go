package engine

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/internal/procutil"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/wire"
)

// Review quorum verdicts and failure classifications aligned with Gas City reviewquorum.
const (
	ReviewVerdictPass             = "pass"
	ReviewVerdictPassWithFindings = "pass_with_findings"
	ReviewVerdictFail             = "fail"
	ReviewVerdictBlocked          = "blocked"

	ReviewFailureNone      = "none"
	ReviewFailureTransient = "transient"
	ReviewFailureHard      = "hard"
)

// Sentinel errors for L2 cross-model review quorum invariants.
var (
	ErrReviewQuorumHeterogeneity = errors.New("engine: L2 review quorum requires >=2 heterogeneous models or harnesses")
	ErrReadOnlyViolation         = errors.New("engine: review lane violated ReadOnlyEnforcement")
)

// ReviewLaneConfig configures one independent reviewer model/harness lane in an L2 quorum.
type ReviewLaneConfig struct {
	ID      string `json:"id"`
	Harness string `json:"harness,omitempty"`
	Model   string `json:"model"`
	Worker  string `json:"worker,omitempty"`
	Runner  string `json:"runner,omitempty"`
}

// ReviewFinding represents one normalized reviewer finding anchored to a diff file and line range.
type ReviewFinding struct {
	Title    string   `json:"title,omitempty"`
	Body     string   `json:"body,omitempty"`
	File     string   `json:"file,omitempty"`
	Start    int      `json:"start,omitempty"`
	End      int      `json:"end,omitempty"`
	Severity string   `json:"severity,omitempty"`
	Lanes    []string `json:"lanes,omitempty"`
}

// ReadOnlyEnforcementResult records before/after Git tree digests proving zero bytes were mutated.
type ReadOnlyEnforcementResult struct {
	Observed       bool     `json:"observed"`
	Enabled        bool     `json:"enabled"`
	Passed         bool     `json:"passed"`
	BaselineHead   string   `json:"baseline_head,omitempty"`
	AfterHead      string   `json:"after_head,omitempty"`
	BaselineStatus string   `json:"baseline_status,omitempty"`
	AfterStatus    string   `json:"after_status,omitempty"`
	Notes          []string `json:"notes,omitempty"`
}

// ReviewLaneOutput records one reviewer lane verdict, findings, and read-only enforcement proof.
type ReviewLaneOutput struct {
	LaneID              string                    `json:"lane_id"`
	Harness             string                    `json:"harness,omitempty"`
	Model               string                    `json:"model"`
	Verdict             string                    `json:"verdict"`
	Summary             string                    `json:"summary,omitempty"`
	FindingsCount       int                       `json:"findings_count"`
	Findings            []ReviewFinding           `json:"findings,omitempty"`
	ReadOnlyEnforcement ReadOnlyEnforcementResult `json:"read_only_enforcement"`
	FailureClass        string                    `json:"failure_class"`
	FailureReason       string                    `json:"failure_reason,omitempty"`
}

// ReviewQuorumConfig configures a multi-model L2 review quorum stage.
type ReviewQuorumConfig struct {
	FactoryID       string             `json:"factory_id,omitempty"`
	RunID           string             `json:"run_id,omitempty"`
	StageRunID      string             `json:"stage_run_id,omitempty"`
	WorkspaceDir    string             `json:"workspace_dir"`
	BaseRef         string             `json:"base_ref,omitempty"`
	Prompt          string             `json:"prompt,omitempty"`
	Lanes           []ReviewLaneConfig `json:"lanes"`
	MinPassRatio    float64            `json:"min_pass_ratio,omitempty"`
	BlockOnSeverity string             `json:"block_on_severity,omitempty"`
	MaxParallel     int                `json:"max_parallel,omitempty"`
}

// ReviewQuorumSummary is the synthesized fan_in verdict across all L2 review lanes.
type ReviewQuorumSummary struct {
	Verdict          string             `json:"verdict"`
	Summary          string             `json:"summary"`
	Passed           bool               `json:"passed"`
	PassRatio        float64            `json:"pass_ratio"`
	MinPassRatio     float64            `json:"min_pass_ratio"`
	BlockOnSeverity  string             `json:"block_on_severity"`
	FindingsCount    int                `json:"findings_count"`
	Findings         []ReviewFinding    `json:"findings,omitempty"`
	FilteredOutCount int                `json:"filtered_out_count,omitempty"`
	ReadOnlyPassed   bool               `json:"read_only_passed"`
	Lanes            []ReviewLaneOutput `json:"lanes"`
}

// ValidateReviewQuorumLanes enforces >=2 lanes with >=2 distinct (harness, model) pairs.
func ValidateReviewQuorumLanes(lanes []ReviewLaneConfig) error {
	if len(lanes) < 2 {
		return fmt.Errorf("%w: got %d lane(s)", ErrReviewQuorumHeterogeneity, len(lanes))
	}
	seenIDs := make(map[string]struct{}, len(lanes))
	distinctPairs := make(map[string]struct{}, len(lanes))
	for i, lane := range lanes {
		id := strings.ToLower(strings.TrimSpace(lane.ID))
		if id == "" {
			return fmt.Errorf("%w: lane[%d] missing id", ErrReviewQuorumHeterogeneity, i)
		}
		if _, dup := seenIDs[id]; dup {
			return fmt.Errorf("%w: duplicate lane id %q", ErrReviewQuorumHeterogeneity, id)
		}
		seenIDs[id] = struct{}{}
		modelKey := strings.ToLower(strings.TrimSpace(lane.Model))
		harnessKey := strings.ToLower(strings.TrimSpace(lane.Harness))
		if modelKey == "" && harnessKey == "" {
			return fmt.Errorf("%w: lane %q requires model or harness", ErrReviewQuorumHeterogeneity, id)
		}
		distinctPairs[harnessKey+"::"+modelKey] = struct{}{}
	}
	if len(distinctPairs) < 2 {
		return fmt.Errorf("%w: all %d lanes share identical model/harness", ErrReviewQuorumHeterogeneity, len(lanes))
	}
	return nil
}

// ComputeValidDiffLines parses a unified git diff and returns valid right-side (file -> line set).
func ComputeValidDiffLines(diffText string) map[string]map[int]struct{} {
	valid := make(map[string]map[int]struct{})
	var (
		curFile string
		curLine int
		inHunk  bool
	)
	for _, rawLine := range strings.Split(strings.ReplaceAll(diffText, "\r\n", "\n"), "\n") {
		switch {
		case strings.HasPrefix(rawLine, "+++ "):
			path := strings.TrimSpace(strings.TrimPrefix(rawLine, "+++ "))
			if path == "/dev/null" {
				curFile = ""
			} else {
				curFile = strings.TrimPrefix(path, "b/")
			}
			inHunk = false
		case strings.HasPrefix(rawLine, "@@ "):
			start, ok := parseUnifiedHunkNewStart(rawLine)
			if ok && curFile != "" {
				curLine = start
				inHunk = true
			} else {
				inHunk = false
			}
		case !inHunk || curFile == "":
			continue
		case strings.HasPrefix(rawLine, "+") && !strings.HasPrefix(rawLine, "+++"):
			if valid[curFile] == nil {
				valid[curFile] = make(map[int]struct{})
			}
			valid[curFile][curLine] = struct{}{}
			curLine++
		case strings.HasPrefix(rawLine, " "):
			if valid[curFile] == nil {
				valid[curFile] = make(map[int]struct{})
			}
			valid[curFile][curLine] = struct{}{}
			curLine++
		case strings.HasPrefix(rawLine, "-"):
		default:
			inHunk = false
		}
	}
	return valid
}

func parseUnifiedHunkNewStart(header string) (int, bool) {
	idx := strings.Index(header, "+")
	if idx < 0 {
		return 0, false
	}
	rest := header[idx+1:]
	end := strings.IndexAny(rest, ", ")
	if end >= 0 {
		rest = rest[:end]
	}
	n, err := strconv.Atoi(strings.TrimSpace(rest))
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// RunReviewQuorum dispatches >=2 heterogeneous read-only lanes and synthesizes the fan_in verdict.
func (s *Service) RunReviewQuorum(ctx context.Context, cfg ReviewQuorumConfig) (ReviewQuorumSummary, error) {
	if err := ValidateReviewQuorumLanes(cfg.Lanes); err != nil {
		return ReviewQuorumSummary{}, err
	}
	if s.runners == nil {
		return ReviewQuorumSummary{}, errors.New("engine: runner manager is not configured")
	}
	if cfg.MinPassRatio <= 0 || cfg.MinPassRatio > 1 {
		cfg.MinPassRatio = 0.5
	}
	blockSev := strings.ToLower(strings.TrimSpace(cfg.BlockOnSeverity))
	if blockSev == "" {
		blockSev = "high"
	}

	diffText := s.captureDiffForReview(ctx, cfg.WorkspaceDir, cfg.BaseRef)
	validLines := ComputeValidDiffLines(diffText)
	globalBefore, hasGlobalSnap := s.captureRepoState(ctx, cfg.WorkspaceDir)

	maxPar := cfg.MaxParallel
	if maxPar <= 0 {
		maxPar = len(cfg.Lanes)
	}
	if maxPar > len(cfg.Lanes) {
		maxPar = len(cfg.Lanes)
	}

	outputs := make([]ReviewLaneOutput, len(cfg.Lanes))
	sem := make(chan struct{}, maxPar)
	var (
		wg      sync.WaitGroup
		snapMu  sync.Mutex
		gitLock sync.Mutex
	)
	for i, lane := range cfg.Lanes {
		wg.Add(1)
		go func(idx int, ln ReviewLaneConfig) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outputs[idx] = ReviewLaneOutput{
					LaneID:        ln.ID,
					Harness:       ln.Harness,
					Model:         ln.Model,
					Verdict:       ReviewVerdictBlocked,
					FailureClass:  ReviewFailureTransient,
					FailureReason: ctx.Err().Error(),
				}
				return
			}

			gitLock.Lock()
			beforeSnap, beforeOK := s.captureRepoState(ctx, cfg.WorkspaceDir)
			gitLock.Unlock()

			prompt := buildReviewLanePrompt(cfg.Prompt, diffText)
			execRes, execErr := s.runners.ExecStage(ctx, runnerhost.StageExecRequest{
				FactoryID:    cfg.FactoryID,
				RunID:        cfg.RunID,
				StageRunID:   firstNonEmpty(cfg.StageRunID, model.NewUUIDv7()),
				WorkspaceDir: cfg.WorkspaceDir,
				Harness:      ln.Harness,
				Model:        ln.Model,
				Prompt:       prompt,
				ReadOnly:     true,
				RunnerID:     ln.Runner,
				SandboxTier:  runnerhost.TierLocalRepo,
			})

			gitLock.Lock()
			afterSnap, afterOK := s.captureRepoState(ctx, cfg.WorkspaceDir)
			gitLock.Unlock()

			ro := compareRepoSnapshots(beforeSnap, beforeOK, afterSnap, afterOK)
			out := parseReviewLaneOutput(ln, execRes.Output, execErr, ro)
			snapMu.Lock()
			outputs[idx] = out
			snapMu.Unlock()
		}(i, lane)
	}
	wg.Wait()

	globalAfter, afterGlobalOK := s.captureRepoState(ctx, cfg.WorkspaceDir)
	globalRO := compareRepoSnapshots(globalBefore, hasGlobalSnap, globalAfter, afterGlobalOK)
	return SynthesizeReviewQuorum(outputs, validLines, cfg.MinPassRatio, blockSev, globalRO), nil
}

// SynthesizeReviewQuorum filters findings to valid diff lines and computes the fan_in verdict.
func SynthesizeReviewQuorum(
	lanes []ReviewLaneOutput,
	validLines map[string]map[int]struct{},
	minPassRatio float64,
	blockOnSeverity string,
	globalRO ReadOnlyEnforcementResult,
) ReviewQuorumSummary {
	if minPassRatio <= 0 || minPassRatio > 1 {
		minPassRatio = 0.5
	}
	blockSev := strings.ToLower(strings.TrimSpace(blockOnSeverity))
	if blockSev == "" {
		blockSev = "high"
	}

	sortedLanes := slices.Clone(lanes)
	slices.SortFunc(sortedLanes, func(a, b ReviewLaneOutput) int {
		return strings.Compare(a.LaneID, b.LaneID)
	})

	roAllPassed := !globalRO.Observed || globalRO.Passed
	passCount := 0
	filteredOut := 0
	dedup := make(map[string]*ReviewFinding)
	var dedupOrder []string

	for i := range sortedLanes {
		ln := &sortedLanes[i]
		if ln.ReadOnlyEnforcement.Enabled && ln.ReadOnlyEnforcement.Observed && !ln.ReadOnlyEnforcement.Passed {
			roAllPassed = false
			ln.Verdict = ReviewVerdictFail
			ln.FailureClass = ReviewFailureHard
			if ln.FailureReason == "" {
				ln.FailureReason = ErrReadOnlyViolation.Error()
			}
		}
		if ln.Verdict == ReviewVerdictPass || ln.Verdict == ReviewVerdictPassWithFindings {
			passCount++
		}
		for _, f := range ln.Findings {
			if !findingWithinValidDiff(f, validLines) {
				filteredOut++
				continue
			}
			sev := normalizeSeverity(f.Severity)
			key := fmt.Sprintf("%s:%d:%d:%s", f.File, f.Start, f.End, strings.ToLower(strings.TrimSpace(f.Title)))
			if existing, ok := dedup[key]; ok {
				if !slices.Contains(existing.Lanes, ln.LaneID) {
					existing.Lanes = append(existing.Lanes, ln.LaneID)
				}
				if severityRank(sev) > severityRank(existing.Severity) {
					existing.Severity = sev
				}
			} else {
				cp := f
				cp.Severity = sev
				cp.Lanes = []string{ln.LaneID}
				dedup[key] = &cp
				dedupOrder = append(dedupOrder, key)
			}
		}
	}

	findings := make([]ReviewFinding, 0, len(dedupOrder))
	hasBlockingFinding := false
	blockRank := severityRank(blockSev)
	for _, k := range dedupOrder {
		f := *dedup[k]
		slices.Sort(f.Lanes)
		findings = append(findings, f)
		if blockSev != "none" && severityRank(f.Severity) >= blockRank {
			hasBlockingFinding = true
		}
	}

	passRatio := 0.0
	if len(sortedLanes) > 0 {
		passRatio = float64(passCount) / float64(len(sortedLanes))
	}

	verdict := ReviewVerdictPass
	passed := true
	summary := fmt.Sprintf("%d/%d review lanes passed", passCount, len(sortedLanes))
	switch {
	case !roAllPassed:
		verdict = ReviewVerdictFail
		passed = false
		summary = "review quorum failed: ReadOnlyEnforcement violation detected"
	case hasBlockingFinding:
		verdict = ReviewVerdictFail
		passed = false
		summary = fmt.Sprintf("review quorum blocked by finding >= %s", blockSev)
	case passRatio < minPassRatio:
		verdict = ReviewVerdictFail
		passed = false
		summary = fmt.Sprintf("review quorum pass ratio %.2f below %.2f", passRatio, minPassRatio)
	case len(findings) > 0:
		verdict = ReviewVerdictPassWithFindings
	}

	return ReviewQuorumSummary{
		Verdict:          verdict,
		Summary:          summary,
		Passed:           passed,
		PassRatio:        passRatio,
		MinPassRatio:     minPassRatio,
		BlockOnSeverity:  blockSev,
		FindingsCount:    len(findings),
		Findings:         findings,
		FilteredOutCount: filteredOut,
		ReadOnlyPassed:   roAllPassed,
		Lanes:            sortedLanes,
	}
}

func findingWithinValidDiff(f ReviewFinding, validLines map[string]map[int]struct{}) bool {
	if len(validLines) == 0 || strings.TrimSpace(f.File) == "" || f.Start <= 0 {
		return true
	}
	cleanFile := strings.TrimPrefix(strings.TrimSpace(f.File), "b/")
	lineSet, ok := validLines[cleanFile]
	if !ok {
		return false
	}
	endLine := f.End
	if endLine < f.Start {
		endLine = f.Start
	}
	for ln := f.Start; ln <= endLine; ln++ {
		if _, exists := lineSet[ln]; exists {
			return true
		}
	}
	return false
}

func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "blocker":
		return "critical"
	case "high", "error":
		return "high"
	case "medium", "warn", "warning":
		return "medium"
	case "low":
		return "low"
	default:
		return "info"
	}
}

func severityRank(s string) int {
	switch normalizeSeverity(s) {
	case "critical":
		return 4
	case "high":
		return 3
	case "medium":
		return 2
	case "low":
		return 1
	default:
		return 0
	}
}

type repoTreeSnapshot struct {
	headSHA    string
	porcelain  string
	diffDigest string
}

func (s *Service) captureRepoState(ctx context.Context, dir string) (repoTreeSnapshot, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return repoTreeSnapshot{}, false
	}
	var snap repoTreeSnapshot
	usedBridge := false
	if s.runners != nil && s.runners.Workspace() != nil {
		res, err := s.runners.Workspace().GitStatus(ctx, wire.HostWorkspaceGitStatusParams{Dir: dir})
		if err == nil {
			snap.headSHA = strings.TrimSpace(res.HeadSHA)
			snap.porcelain = strings.TrimSpace(res.Porcelain)
			usedBridge = true
		}
	}
	if !usedBridge {
		head, err := runEngineGit(ctx, dir, "rev-parse", "HEAD")
		if err != nil {
			return repoTreeSnapshot{}, false
		}
		porcelain, err := runEngineGit(ctx, dir, "status", "--porcelain", "--untracked-files=all")
		if err != nil {
			return repoTreeSnapshot{}, false
		}
		snap.headSHA = strings.TrimSpace(head)
		snap.porcelain = strings.TrimSpace(porcelain)
	}
	h := sha256.New()
	if diffOut, err := runEngineGit(ctx, dir, "diff", "HEAD"); err == nil {
		h.Write([]byte(diffOut))
	}
	for _, line := range strings.Split(snap.porcelain, "\n") {
		if strings.HasPrefix(line, "?? ") {
			rel := strings.TrimSpace(strings.TrimPrefix(line, "?? "))
			h.Write([]byte(rel))
			h.Write([]byte{0})
			if raw, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel))); err == nil {
				h.Write(raw)
			}
			h.Write([]byte{0})
		}
	}
	snap.diffDigest = hex.EncodeToString(h.Sum(nil))
	return snap, true
}

func compareRepoSnapshots(
	before repoTreeSnapshot, beforeOK bool,
	after repoTreeSnapshot, afterOK bool,
) ReadOnlyEnforcementResult {
	res := ReadOnlyEnforcementResult{
		Enabled:        true,
		Observed:       beforeOK && afterOK,
		Passed:         true,
		BaselineHead:   before.headSHA,
		AfterHead:      after.headSHA,
		BaselineStatus: before.porcelain,
		AfterStatus:    after.porcelain,
	}
	if !res.Observed {
		return res
	}
	if before.headSHA != after.headSHA {
		res.Passed = false
		res.Notes = append(res.Notes, fmt.Sprintf("HEAD changed from %s to %s", before.headSHA, after.headSHA))
	}
	if before.porcelain != after.porcelain {
		res.Passed = false
		res.Notes = append(res.Notes, "git status porcelain mutated during read-only review")
	}
	if before.diffDigest != after.diffDigest {
		res.Passed = false
		res.Notes = append(res.Notes, "working tree diff digest mutated during read-only review")
	}
	return res
}

func (s *Service) captureDiffForReview(ctx context.Context, dir, baseRef string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return ""
	}
	if s.runners != nil && s.runners.Workspace() != nil {
		res, err := s.runners.Workspace().GitDiff(ctx, wire.HostWorkspaceGitDiffParams{
			Dir:     dir,
			BaseRef: baseRef,
		})
		if err == nil && res.Diff != "" {
			return res.Diff
		}
	}
	if strings.TrimSpace(baseRef) != "" {
		if diff, err := runEngineGit(ctx, dir, "diff", strings.TrimSpace(baseRef)+"..HEAD"); err == nil && diff != "" {
			return diff
		}
	}
	if diff, err := runEngineGit(ctx, dir, "diff", "HEAD~1..HEAD"); err == nil && diff != "" {
		return diff
	}
	diff, _ := runEngineGit(ctx, dir, "diff", "HEAD")
	return diff
}

func buildReviewLanePrompt(basePrompt, diffText string) string {
	var b strings.Builder
	if strings.TrimSpace(basePrompt) != "" {
		b.WriteString(strings.TrimSpace(basePrompt))
		b.WriteString("\n\n")
	} else {
		b.WriteString("Perform a strict read-only code review. Return JSON with verdict, summary, and findings.\n\n")
	}
	if diffText != "" {
		b.WriteString("```diff\n")
		if len(diffText) > 32*1024 {
			b.WriteString(diffText[:32*1024])
			b.WriteString("\n...[truncated]\n")
		} else {
			b.WriteString(diffText)
		}
		b.WriteString("\n```\n")
	}
	return b.String()
}

func parseReviewLaneOutput(
	lane ReviewLaneConfig,
	rawOutput string,
	execErr error,
	ro ReadOnlyEnforcementResult,
) ReviewLaneOutput {
	out := ReviewLaneOutput{
		LaneID:              lane.ID,
		Harness:             lane.Harness,
		Model:               lane.Model,
		Verdict:             ReviewVerdictPass,
		ReadOnlyEnforcement: ro,
		FailureClass:        ReviewFailureNone,
	}
	if ro.Observed && !ro.Passed {
		out.Verdict = ReviewVerdictFail
		out.FailureClass = ReviewFailureHard
		out.FailureReason = ErrReadOnlyViolation.Error()
		return out
	}
	if execErr != nil {
		out.Verdict = ReviewVerdictBlocked
		out.FailureClass = ReviewFailureTransient
		out.FailureReason = execErr.Error()
		return out
	}
	var parsed struct {
		Verdict  string          `json:"verdict"`
		Summary  string          `json:"summary"`
		Findings []ReviewFinding `json:"findings"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(rawOutput)), &parsed); err == nil {
		if v := strings.ToLower(strings.TrimSpace(parsed.Verdict)); v != "" {
			out.Verdict = v
		}
		out.Summary = strings.TrimSpace(parsed.Summary)
		out.Findings = parsed.Findings
		out.FindingsCount = len(parsed.Findings)
		if out.Verdict == ReviewVerdictPass && len(out.Findings) > 0 {
			out.Verdict = ReviewVerdictPassWithFindings
		}
	} else {
		out.Summary = strings.TrimSpace(rawOutput)
	}
	return out
}

func (s *Service) executeReviewQuorumStage(
	ctx context.Context,
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	row *activeStageRow,
	workDir string,
) (stageExecOutcome, bool, error) {
	cfg, ok := extractReviewQuorumConfig(run, stage, row.id, workDir)
	if !ok {
		return stageExecOutcome{}, false, nil
	}
	summary, err := s.RunReviewQuorum(ctx, cfg)
	if err != nil {
		return stageExecOutcome{
			outcome:      "failed",
			stageStatus:  model.StageRunFailed,
			stopReason:   model.StopReasonCompleted,
			errorMessage: err.Error(),
			exitCode:     1,
		}, true, nil
	}
	outBytes, _ := json.Marshal(summary)
	var outMap map[string]any
	_ = json.Unmarshal(outBytes, &outMap)
	outcome := "succeeded"
	stStatus := model.StageRunSucceeded
	exitCode := 0
	errMsg := ""
	if !summary.Passed {
		outcome = "failed"
		stStatus = model.StageRunFailed
		exitCode = 1
		errMsg = summary.Summary
	}
	return stageExecOutcome{
		outcome:      outcome,
		stageStatus:  stStatus,
		stopReason:   model.StopReasonCompleted,
		outputJSON:   string(outBytes),
		outputMap:    outMap,
		checksPassed: summary.Passed,
		exitCode:     exitCode,
		errorMessage: errMsg,
	}, true, nil
}

func extractReviewQuorumConfig(
	run *loadedBlueprintRun,
	stage *blueprint.CompiledStage,
	stageRunID, workDir string,
) (ReviewQuorumConfig, bool) {
	raw, ok := lookupStageExt(stage, "reviewQuorum", "review_quorum")
	if !ok {
		return ReviewQuorumConfig{}, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return ReviewQuorumConfig{}, false
	}
	var cfg ReviewQuorumConfig
	if err := json.Unmarshal(b, &cfg); err != nil {
		return ReviewQuorumConfig{}, false
	}
	cfg.FactoryID = run.factoryID
	cfg.RunID = run.id
	cfg.StageRunID = stageRunID
	cfg.WorkspaceDir = workDir
	if cfg.BaseRef == "" {
		cfg.BaseRef = run.dag.BaseRef
	}
	if cfg.Prompt == "" {
		cfg.Prompt = stage.Prompt
	}
	return cfg, true
}

func runEngineGit(ctx context.Context, dir string, args ...string) (string, error) {
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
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
