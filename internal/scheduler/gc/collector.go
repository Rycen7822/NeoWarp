package gc

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/protocol/researchv1"
)

// CollectorOption configures a bounded checkpoint Collector.
type CollectorOption func(*Collector)

// WithAuditSink attaches an immutable AuditSink to receive sweep and
// per-checkpoint retention/eviction events.
func WithAuditSink(sink AuditSink) CollectorOption {
	return func(c *Collector) {
		c.auditSink = sink
	}
}

// WithClock overrides the timestamp source for emitted audit events.
func WithClock(now func() time.Time) CollectorOption {
	return func(c *Collector) {
		c.now = now
	}
}

// Collector executes bounded training checkpoint garbage collection strictly
// within each run's artifact root while preserving run metadata and emitting
// immutable audit trails.
type Collector struct {
	auditSink AuditSink
	now       func() time.Time
	eventSeq  atomic.Uint64
}

// NewCollector constructs a bounded checkpoint Collector.
func NewCollector(opts ...CollectorOption) *Collector {
	c := &Collector{}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// SweepRequest defines one bounded checkpoint GC evaluation or apply pass.
type SweepRequest struct {
	RunID        string
	ArtifactRoot string
	RunStatus    domain.ResearchRunStatus
	RunOutcome   domain.RunOutcome
	Policy       researchv1.CheckpointGCPolicy
	Checkpoints  []researchv1.CheckpointRecord
	// InvalidIDs optionally marks checkpoint IDs that failed integrity checks
	// and must not be chosen as the most recent valid ("last") or "best" checkpoint.
	InvalidIDs map[string]bool
	DryRun     bool
	Reason     string
}

// SweepResult summarizes the deterministic outcome and emitted immutable audit
// events of a checkpoint GC sweep.
type SweepResult struct {
	RunID                 string
	DryRun                bool
	Plan                  researchv1.CheckpointGCPlan
	KeptIDs               []string
	EvictedIDs            []string
	RetainedBytes         int64
	ReclaimedBytes        int64
	PlannedReclaimedBytes int64
	RunMetadataPreserved  bool
	SweepEvent            researchv1.CheckpointGCAuditEvent
	AuditRecords          []CheckpointAuditRecord
}

// RefusePurgeRunMetadata enforces ADE §8.1 permanent preservation of failed,
// negative, and aborted run metadata records.
func RefusePurgeRunMetadata(run domain.ResearchRun) error {
	switch run.Status {
	case domain.RunFailed, domain.RunNegative, domain.RunAborted:
		return fmt.Errorf(
			"%w: %w: run %q (%s) metadata cannot be deleted",
			ErrRunMetadataPreserved, domain.ErrRunPreservedPermanently, run.RunID, run.Status,
		)
	default:
		return fmt.Errorf(
			"%w: %w: run %q metadata must be preserved; GC only evicts excess checkpoint files",
			ErrRunMetadataPreserved, domain.ErrRunPreservedPermanently, run.RunID,
		)
	}
}

// RefusePurgeProvenanceRun enforces permanent preservation of provenance run
// records (including failed, negative, and interrupted runs).
func RefusePurgeProvenanceRun(run domain.ProvenanceRun) error {
	return fmt.Errorf(
		"%w: %w: provenance run %q (%s) metadata cannot be deleted",
		ErrRunMetadataPreserved, domain.ErrRunPreservedPermanently, run.ID, run.Outcome,
	)
}

type evaluatedCheckpoint struct {
	record       researchv1.CheckpointRecord
	sanitized    researchv1.CheckpointRecord
	absPath      string
	resolvedPath string
	exists       bool
	info         os.FileInfo
	diskBytes    int64
	nonFinite    bool
	markedBad    bool
	validForSel  bool
}

// Sweep evaluates req.Policy over req.Checkpoints, enforces strict artifact-root
// path containment, optionally deletes excess checkpoints (when DryRun=false),
// preserves all run metadata files, and emits immutable audit records.
func (c *Collector) Sweep(ctx context.Context, req SweepRequest) (SweepResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return SweepResult{}, err
	}
	runID := strings.TrimSpace(req.RunID)
	if runID == "" {
		return SweepResult{}, fmt.Errorf("%w: run_id is required", ErrInvalidSweep)
	}
	if req.RunStatus != "" && !req.RunStatus.Valid() {
		return SweepResult{}, fmt.Errorf("%w: invalid run_status %q", ErrInvalidSweep, req.RunStatus)
	}
	if req.RunOutcome != "" && !req.RunOutcome.Valid() {
		return SweepResult{}, fmt.Errorf("%w: invalid run_outcome %q", ErrInvalidSweep, req.RunOutcome)
	}

	policy := normalizePolicy(req.Policy)
	if err := policy.Validate(); err != nil {
		return SweepResult{}, err
	}

	canonicalRoot, err := ResolveArtifactRoot(req.ArtifactRoot)
	if err != nil {
		return SweepResult{}, err
	}

	evaluated, err := evaluateCheckpoints(canonicalRoot, runID, req.Checkpoints, req.InvalidIDs)
	if err != nil {
		return SweepResult{}, err
	}

	planOut, err := computeBoundedPlan(policy, evaluated)
	if err != nil {
		return SweepResult{}, err
	}

	// Cross-check with protocol/researchv1.PlanCheckpointGC when every checkpoint
	// is valid and retention stays within policy count/byte bounds.
	if err := verifyProtocolConsistency(policy, evaluated, planOut); err != nil {
		return SweepResult{}, err
	}

	reclaimedByID := make(map[string]int64, len(planOut.evicted))
	var actualReclaimed int64

	if !req.DryRun {
		for _, id := range planOut.evicted {
			if err := ctx.Err(); err != nil {
				return SweepResult{}, err
			}
			item := planOut.byID[id]
			if !item.exists {
				reclaimedByID[id] = 0
				continue
			}
			// Re-verify path containment immediately prior to deletion.
			verifiedPath, stillExists, info, vErr := ResolveContainedPath(canonicalRoot, item.record.Path)
			if vErr != nil {
				return SweepResult{}, vErr
			}
			if !stillExists {
				reclaimedByID[id] = 0
				continue
			}
			bytesBefore, sizeErr := MeasureContainedSize(canonicalRoot, verifiedPath, info)
			if sizeErr != nil {
				return SweepResult{}, sizeErr
			}
			if info.IsDir() {
				if remErr := os.RemoveAll(verifiedPath); remErr != nil {
					return SweepResult{}, fmt.Errorf("remove checkpoint dir %q: %w", id, remErr)
				}
			} else {
				if remErr := os.Remove(verifiedPath); remErr != nil {
					return SweepResult{}, fmt.Errorf("remove checkpoint file %q: %w", id, remErr)
				}
			}
			reclaimedByID[id] = bytesBefore
			actualReclaimed += bytesBefore
		}
	}

	now := c.nowUTC()
	sweepEventID := c.nextEventID("gc-sweep", runID, now)
	sweepReason := strings.TrimSpace(req.Reason)
	if sweepReason == "" {
		sweepReason = fmt.Sprintf("bounded %s checkpoint sweep", policy.Mode)
	}

	auditReclaimed := actualReclaimed
	if req.DryRun {
		auditReclaimed = planOut.plan.ReclaimedBytes
	}

	sweepEvent := researchv1.CheckpointGCAuditEvent{
		Version:             researchv1.Version1,
		SchemaVersion:       researchv1.SchemaVersion,
		EventID:             sweepEventID,
		RunID:               runID,
		PolicyMode:          policy.Mode,
		KeptCheckpointIDs:   append([]string(nil), planOut.kept...),
		PrunedCheckpointIDs: append([]string(nil), planOut.evicted...),
		RetainedBytes:       planOut.plan.RetainedBytes,
		ReclaimedBytes:      auditReclaimed,
		Reason:              sweepReason,
		DryRun:              req.DryRun,
		OccurredAt:          now,
	}
	if err := sweepEvent.Validate(); err != nil {
		return SweepResult{}, err
	}

	allIDs := make([]string, 0, len(evaluated))
	for _, ev := range evaluated {
		allIDs = append(allIDs, ev.record.CheckpointID)
	}
	sort.Strings(allIDs)

	auditRecords := make([]CheckpointAuditRecord, 0, len(allIDs))
	for _, id := range allIDs {
		item := planOut.byID[id]
		_, isKept := planOut.keepSet[id]
		action := ActionEvicted
		var bytesRetained int64
		var bytesReclaimed int64
		if isKept {
			action = ActionRetained
			bytesRetained = effectiveSize(item)
		} else if !req.DryRun {
			bytesReclaimed = reclaimedByID[id]
		}
		rec := CheckpointAuditRecord{
			EventID:        c.nextEventID("gc-ckpt", id, now),
			SweepEventID:   sweepEventID,
			RunID:          runID,
			CheckpointID:   id,
			Action:         action,
			Reason:         planOut.reasons[id],
			BytesRetained:  bytesRetained,
			BytesReclaimed: bytesReclaimed,
			DryRun:         req.DryRun,
			Timestamp:      now,
		}
		if err := rec.Validate(); err != nil {
			return SweepResult{}, err
		}
		auditRecords = append(auditRecords, rec)
	}

	if c.auditSink != nil {
		if err := c.auditSink.RecordSweep(sweepEvent, auditRecords); err != nil {
			return SweepResult{}, err
		}
	}

	return SweepResult{
		RunID:                 runID,
		DryRun:                req.DryRun,
		Plan:                  planOut.plan,
		KeptIDs:               append([]string(nil), planOut.kept...),
		EvictedIDs:            append([]string(nil), planOut.evicted...),
		RetainedBytes:         planOut.plan.RetainedBytes,
		ReclaimedBytes:        actualReclaimed,
		PlannedReclaimedBytes: planOut.plan.ReclaimedBytes,
		RunMetadataPreserved:  true,
		SweepEvent:            sweepEvent,
		AuditRecords:          auditRecords,
	}, nil
}

func (c *Collector) nowUTC() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

func (c *Collector) nextEventID(prefix, scope string, now time.Time) string {
	seq := c.eventSeq.Add(1)
	return fmt.Sprintf("%s-%s-%d-%d", prefix, scope, now.UnixNano(), seq)
}

func normalizePolicy(p researchv1.CheckpointGCPolicy) researchv1.CheckpointGCPolicy {
	if p.Mode == "" && p.KeepBest == 0 && p.KeepLast == 0 &&
		p.MaxTotalBytes == 0 && p.MaxCheckpoints == 0 && strings.TrimSpace(p.MetricName) != "" {
		return researchv1.DefaultCheckpointGCPolicy(p.MetricName, p.HigherIsBetter)
	}
	return p
}

func evaluateCheckpoints(
	canonicalRoot, runID string,
	records []researchv1.CheckpointRecord,
	invalidIDs map[string]bool,
) ([]evaluatedCheckpoint, error) {
	seen := make(map[string]struct{}, len(records))
	out := make([]evaluatedCheckpoint, 0, len(records))
	anyExists := false

	for _, rec := range records {
		if strings.TrimSpace(rec.CheckpointID) == "" {
			return nil, fmt.Errorf("%w: checkpoint_id is required", ErrInvalidSweep)
		}
		if _, dup := seen[rec.CheckpointID]; dup {
			return nil, fmt.Errorf("%w: duplicate checkpoint_id %q", ErrInvalidSweep, rec.CheckpointID)
		}
		seen[rec.CheckpointID] = struct{}{}

		if rec.RunID != runID {
			return nil, fmt.Errorf(
				"%w: checkpoint %q belongs to run %q, expected %q",
				ErrInvalidSweep, rec.CheckpointID, rec.RunID, runID,
			)
		}

		absPath, exists, info, err := ResolveContainedPath(canonicalRoot, rec.Path)
		if err != nil {
			return nil, err
		}
		var diskBytes int64
		resolvedPath := absPath
		if exists {
			anyExists = true
			if rp, rerr := filepath.EvalSymlinks(absPath); rerr == nil {
				resolvedPath = filepath.Clean(rp)
			}
			diskBytes, err = MeasureContainedSize(canonicalRoot, absPath, info)
			if err != nil {
				return nil, err
			}
		}

		sanitized := rec
		nonFinite := false
		if rec.MetricValue != nil && (math.IsNaN(*rec.MetricValue) || math.IsInf(*rec.MetricValue, 0)) {
			nonFinite = true
			sanitized.MetricValue = nil
		}
		if err := sanitized.Validate(); err != nil {
			return nil, err
		}

		markedBad := invalidIDs != nil && invalidIDs[rec.CheckpointID]
		out = append(out, evaluatedCheckpoint{
			record:       rec,
			sanitized:    sanitized,
			absPath:      absPath,
			resolvedPath: resolvedPath,
			exists:       exists,
			info:         info,
			diskBytes:    diskBytes,
			nonFinite:    nonFinite,
			markedBad:    markedBad,
		})
	}

	if err := verifyNoOverlappingCheckpointPaths(out); err != nil {
		return nil, err
	}

	for i := range out {
		if out[i].markedBad {
			out[i].validForSel = false
			continue
		}
		if anyExists && !out[i].exists {
			out[i].validForSel = false
			continue
		}
		out[i].validForSel = true
	}
	return out, nil
}

func verifyNoOverlappingCheckpointPaths(items []evaluatedCheckpoint) error {
	for i := 0; i < len(items); i++ {
		absI := canonicalPathKey(items[i].absPath)
		resI := canonicalPathKey(items[i].resolvedPath)
		for j := i + 1; j < len(items); j++ {
			absJ := canonicalPathKey(items[j].absPath)
			resJ := canonicalPathKey(items[j].resolvedPath)
			if pathsEqualOrOverlap(absI, absJ) || pathsEqualOrOverlap(resI, resJ) {
				return fmt.Errorf(
					"%w: checkpoints %q (%q) and %q (%q) have duplicate or overlapping paths",
					ErrInvalidSweep,
					items[i].record.CheckpointID, items[i].record.Path,
					items[j].record.CheckpointID, items[j].record.Path,
				)
			}
		}
	}
	return nil
}

func canonicalPathKey(p string) string {
	slash := filepath.ToSlash(filepath.Clean(p))
	if runtime.GOOS == "windows" {
		return strings.ToLower(slash)
	}
	return slash
}

func pathsEqualOrOverlap(a, b string) bool {
	if a == b {
		return true
	}
	return strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

type boundedPlanOutput struct {
	plan    researchv1.CheckpointGCPlan
	kept    []string
	evicted []string
	keepSet map[string]struct{}
	reasons map[string]string
	byID    map[string]evaluatedCheckpoint
	trimmed bool
}

func computeBoundedPlan(
	policy researchv1.CheckpointGCPolicy,
	items []evaluatedCheckpoint,
) (boundedPlanOutput, error) {
	byID := make(map[string]evaluatedCheckpoint, len(items))
	for _, it := range items {
		byID[it.record.CheckpointID] = it
	}

	pinnedSet := make(map[string]struct{})
	if policy.ProtectPinned {
		for _, it := range items {
			if it.record.Pinned {
				pinnedSet[it.record.CheckpointID] = struct{}{}
			}
		}
	}

	var validItems []evaluatedCheckpoint
	for _, it := range items {
		if it.validForSel {
			validItems = append(validItems, it)
		}
	}

	// Rank last-K by Step desc, CreatedAt desc, CheckpointID desc.
	byRecency := append([]evaluatedCheckpoint(nil), validItems...)
	sort.Slice(byRecency, func(i, j int) bool {
		a, b := byRecency[i].record, byRecency[j].record
		if a.Step != b.Step {
			return a.Step > b.Step
		}
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.After(b.CreatedAt)
		}
		return a.CheckpointID > b.CheckpointID
	})
	lastRank := make(map[string]int)
	for i := 0; i < len(byRecency) && i < policy.KeepLast; i++ {
		lastRank[byRecency[i].record.CheckpointID] = i
	}

	// Rank best-K among valid checkpoints with finite MetricValue (ignoring NaN/Inf).
	var scored []evaluatedCheckpoint
	for _, it := range validItems {
		if it.sanitized.MetricValue != nil {
			scored = append(scored, it)
		}
	}
	sort.Slice(scored, func(i, j int) bool {
		a, b := *scored[i].sanitized.MetricValue, *scored[j].sanitized.MetricValue
		if a != b {
			if policy.HigherIsBetter {
				return a > b
			}
			return a < b
		}
		if scored[i].record.Step != scored[j].record.Step {
			return scored[i].record.Step > scored[j].record.Step
		}
		return scored[i].record.CheckpointID < scored[j].record.CheckpointID
	})
	bestRank := make(map[string]int)
	for i := 0; i < len(scored) && i < policy.KeepBest; i++ {
		bestRank[scored[i].record.CheckpointID] = i
	}

	keepSet := make(map[string]struct{})
	for id := range pinnedSet {
		keepSet[id] = struct{}{}
	}
	for id := range lastRank {
		keepSet[id] = struct{}{}
	}
	for id := range bestRank {
		keepSet[id] = struct{}{}
	}

	// Enforce MaxCheckpoints and MaxTotalBytes for best_k_and_last without ever
	// evicting pinned checkpoints, primary best (rank 0), or primary last (rank 0).
	trimmedByBudget := make(map[string]bool)
	if exceedsBounds(policy, keepSet, byID) {
		var trimOrder []string
		// Candidate secondary last slots (oldest first).
		for i := len(byRecency) - 1; i >= 1; i-- {
			if i >= policy.KeepLast {
				continue
			}
			id := byRecency[i].record.CheckpointID
			if isAnchor(id, pinnedSet, bestRank, lastRank) {
				continue
			}
			if _, ok := keepSet[id]; ok {
				trimOrder = append(trimOrder, id)
			}
		}
		// Candidate secondary best slots (worst first).
		for i := len(scored) - 1; i >= 1; i-- {
			if i >= policy.KeepBest {
				continue
			}
			id := scored[i].record.CheckpointID
			if isAnchor(id, pinnedSet, bestRank, lastRank) {
				continue
			}
			if _, ok := keepSet[id]; ok {
				trimOrder = append(trimOrder, id)
			}
		}
		for _, id := range trimOrder {
			if !exceedsBounds(policy, keepSet, byID) {
				break
			}
			if _, ok := keepSet[id]; ok {
				delete(keepSet, id)
				delete(bestRank, id)
				delete(lastRank, id)
				trimmedByBudget[id] = true
			}
		}
	}

	var kept []string
	var evicted []string
	var retainedBytes int64
	var reclaimedBytes int64
	reasons := make(map[string]string, len(items))

	for _, it := range items {
		id := it.record.CheckpointID
		sz := effectiveSize(it)
		if _, ok := keepSet[id]; ok {
			kept = append(kept, id)
			retainedBytes += sz
			reasons[id] = buildKeepReason(id, bestRank, lastRank, pinnedSet)
		} else {
			evicted = append(evicted, id)
			reclaimedBytes += sz
			reasons[id] = buildEvictReason(it, trimmedByBudget[id])
		}
	}
	sort.Strings(kept)
	sort.Strings(evicted)

	plan := researchv1.CheckpointGCPlan{
		KeepIDs:        kept,
		PruneIDs:       evicted,
		RetainedBytes:  retainedBytes,
		ReclaimedBytes: reclaimedBytes,
	}
	return boundedPlanOutput{
		plan:    plan,
		kept:    kept,
		evicted: evicted,
		keepSet: keepSet,
		reasons: reasons,
		byID:    byID,
		trimmed: len(trimmedByBudget) > 0,
	}, nil
}

func verifyProtocolConsistency(
	policy researchv1.CheckpointGCPolicy,
	items []evaluatedCheckpoint,
	out boundedPlanOutput,
) error {
	if out.trimmed {
		return nil
	}
	for _, it := range items {
		if !it.validForSel {
			return nil
		}
	}
	sanitized := make([]researchv1.CheckpointRecord, len(items))
	for i, it := range items {
		sanitized[i] = it.sanitized
	}
	protoPlan, err := researchv1.PlanCheckpointGC(policy, sanitized)
	if err != nil {
		return err
	}
	if strings.Join(protoPlan.KeepIDs, ",") != strings.Join(out.kept, ",") ||
		strings.Join(protoPlan.PruneIDs, ",") != strings.Join(out.evicted, ",") {
		return fmt.Errorf(
			"%w: internal plan diverged from researchv1.PlanCheckpointGC (keep=%v vs %v)",
			ErrInvalidSweep, out.kept, protoPlan.KeepIDs,
		)
	}
	return nil
}

func isAnchor(
	id string,
	pinnedSet map[string]struct{},
	bestRank map[string]int,
	lastRank map[string]int,
) bool {
	if _, ok := pinnedSet[id]; ok {
		return true
	}
	if r, ok := bestRank[id]; ok && r == 0 {
		return true
	}
	if r, ok := lastRank[id]; ok && r == 0 {
		return true
	}
	return false
}

func exceedsBounds(
	policy researchv1.CheckpointGCPolicy,
	keepSet map[string]struct{},
	byID map[string]evaluatedCheckpoint,
) bool {
	if len(keepSet) > policy.MaxCheckpoints {
		return true
	}
	var sum int64
	for id := range keepSet {
		sum += effectiveSize(byID[id])
	}
	return sum > policy.MaxTotalBytes
}

func effectiveSize(it evaluatedCheckpoint) int64 {
	if it.exists {
		return it.diskBytes
	}
	return it.record.SizeBytes
}

func buildKeepReason(
	id string,
	bestRank map[string]int,
	lastRank map[string]int,
	pinnedSet map[string]struct{},
) string {
	var parts []string
	if _, ok := bestRank[id]; ok {
		parts = append(parts, "best")
	}
	if _, ok := lastRank[id]; ok {
		parts = append(parts, "last")
	}
	if _, ok := pinnedSet[id]; ok {
		parts = append(parts, "pinned")
	}
	if len(parts) == 0 {
		return "retained"
	}
	return strings.Join(parts, "+")
}

func buildEvictReason(it evaluatedCheckpoint, trimmedByBudget bool) string {
	if !it.validForSel {
		return "evicted_invalid"
	}
	if trimmedByBudget {
		return "evicted_budget_bound"
	}
	if it.nonFinite {
		return "evicted_non_finite_metric"
	}
	return "evicted_excess"
}
