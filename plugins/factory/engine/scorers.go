package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/blueprint"
	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/runnerhost"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// ScorerEvalInput carries isolated scorer defaults and target output for L3 LLM-as-a-Judge runs.
type ScorerEvalInput struct {
	FactoryID      string
	BlueprintRunID string
	StageRunID     string
	StageKey       string
	Worker         string
	WorkspaceDir   string
	Scorer         *blueprint.CompiledScorer
	OutputJSON     string
}

// ScorerEvalOutput captures the normalized classification label, score, and optional rationale.
type ScorerEvalOutput struct {
	LabelValue string  `json:"label_value"`
	Score      float64 `json:"score"`
	Rationale  string  `json:"rationale,omitempty"`
}

// ScorerEvalFunc executes one L3 scorer judge evaluation without blocking stage or PR progress.
type ScorerEvalFunc func(ctx context.Context, in ScorerEvalInput) (ScorerEvalOutput, error)

// ScorerEvaluationRecord represents one persisted row in scorer_evaluations.
type ScorerEvaluationRecord struct {
	ID                  string  `json:"id"`
	FactoryID           string  `json:"factory_id"`
	BlueprintRunID      string  `json:"blueprint_run_id"`
	StageRunID          string  `json:"stage_run_id,omitempty"`
	ScorerSlug          string  `json:"scorer_slug"`
	LabelValue          string  `json:"label_value"`
	Score               float64 `json:"score"`
	Passed              bool    `json:"passed"`
	RationaleBlobSHA256 string  `json:"rationale_blob_sha256,omitempty"`
	CreatedAtMS         int64   `json:"created_at_ms"`
}

// ShouldSampleScorer applies deterministic uniform sampling for fraction (0..1] or percent (1..100].
func ShouldSampleScorer(samplingRate float64, key string) bool {
	if samplingRate <= 0 {
		return false
	}
	if samplingRate > 1 {
		samplingRate = samplingRate / 100.0
	}
	if samplingRate >= 1 {
		return true
	}
	sum := sha256.Sum256([]byte(key))
	v := float64(binary.BigEndian.Uint64(sum[:8])) / float64(math.MaxUint64)
	return v < samplingRate
}

// ListScorerEvaluations reads persisted L3 scorer evaluations via the read-only pool.
func (s *Service) ListScorerEvaluations(
	ctx context.Context,
	factoryID, blueprintRunID, scorerSlug string,
	limit int,
) ([]ScorerEvaluationRecord, error) {
	if s.st == nil {
		return nil, fmt.Errorf("%w: store is required", store.ErrInvalidArgument)
	}
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	var out []ScorerEvaluationRecord
	err := s.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		query := `SELECT id, factory_id, blueprint_run_id, stage_run_id, scorer_slug,
		                 label_value, score, passed, rationale_blob_sha256, created_at_ms
		          FROM scorer_evaluations WHERE 1=1`
		var args []any
		if fid := strings.TrimSpace(factoryID); fid != "" {
			query += ` AND factory_id = ?`
			args = append(args, fid)
		}
		if rid := strings.TrimSpace(blueprintRunID); rid != "" {
			query += ` AND blueprint_run_id = ?`
			args = append(args, rid)
		}
		if slug := strings.TrimSpace(scorerSlug); slug != "" {
			query += ` AND scorer_slug = ?`
			args = append(args, slug)
		}
		query += ` ORDER BY created_at_ms DESC, id DESC LIMIT ?`
		args = append(args, limit)

		rows, err := tx.QueryContext(rctx, query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var (
				rec        ScorerEvaluationRecord
				stageRunID sql.NullString
				passedInt  int
				ratSHA     sql.NullString
			)
			if err := rows.Scan(
				&rec.ID, &rec.FactoryID, &rec.BlueprintRunID, &stageRunID, &rec.ScorerSlug,
				&rec.LabelValue, &rec.Score, &passedInt, &ratSHA, &rec.CreatedAtMS,
			); err != nil {
				return err
			}
			rec.StageRunID = stageRunID.String
			rec.Passed = passedInt != 0
			rec.RationaleBlobSHA256 = ratSHA.String
			out = append(out, rec)
		}
		return rows.Err()
	})
	return out, err
}

// WaitScorers waits until all currently queued async L3 scorer evaluations finish or ctx cancels.
func (s *Service) WaitScorers(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		s.scorerWg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) enqueueAsyncScorers(
	run *loadedBlueprintRun,
	stageRunID, stageKey, workerName, outputJSON, workspaceDir string,
) {
	if run == nil || run.bp == nil || len(run.bp.Scorers) == 0 {
		return
	}
	if s.scorerEval == nil && s.runners == nil {
		return
	}
	slugs := make([]string, 0, len(run.bp.Scorers))
	for slug := range run.bp.Scorers {
		slugs = append(slugs, slug)
	}
	slices.Sort(slugs)

	for _, slug := range slugs {
		sc := run.bp.Scorers[slug]
		if sc == nil || !scorerMatchesTarget(sc, stageKey, workerName) {
			continue
		}
		sampleKey := run.id + ":" + stageRunID + ":" + sc.Slug
		if !ShouldSampleScorer(sc.SamplingRate, sampleKey) {
			continue
		}
		in := ScorerEvalInput{
			FactoryID:      run.factoryID,
			BlueprintRunID: run.id,
			StageRunID:     stageRunID,
			StageKey:       stageKey,
			Worker:         workerName,
			WorkspaceDir:   workspaceDir,
			Scorer:         sc,
			OutputJSON:     outputJSON,
		}
		s.scorerWg.Add(1)
		go func(job ScorerEvalInput) {
			defer s.scorerWg.Done()
			evalCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			s.runSingleAsyncScorer(evalCtx, job)
		}(in)
	}
}

func scorerMatchesTarget(sc *blueprint.CompiledScorer, stageKey, workerName string) bool {
	if len(sc.Stages) > 0 && !slices.Contains(sc.Stages, stageKey) {
		return false
	}
	if len(sc.Workers) > 0 && !slices.Contains(sc.Workers, workerName) {
		return false
	}
	return true
}

func (s *Service) runSingleAsyncScorer(ctx context.Context, job ScorerEvalInput) {
	var (
		evalOut ScorerEvalOutput
		err     error
	)
	if s.scorerEval != nil {
		evalOut, err = s.scorerEval(ctx, job)
	} else {
		evalOut, err = s.evalScorerViaRunner(ctx, job)
	}
	if err != nil {
		s.emitEvent("scorer.failed", map[string]any{
			"factory_id":       job.FactoryID,
			"blueprint_run_id": job.BlueprintRunID,
			"stage_run_id":     job.StageRunID,
			"scorer_slug":      job.Scorer.Slug,
			"error":            err.Error(),
		})
		return
	}

	label, score := normalizeScorerOutcome(job.Scorer, evalOut)
	passingScore := job.Scorer.PassingScore
	if passingScore <= 0 {
		passingScore = 0.5
	}
	passed := score >= passingScore

	var rationaleSHA string
	if strings.TrimSpace(evalOut.Rationale) != "" && s.cas != nil {
		if digest, putErr := s.cas.Put([]byte(evalOut.Rationale)); putErr == nil {
			rationaleSHA = digest
		}
	}

	evalID := model.NewUUIDv7()
	nowMS := s.nowMS()
	passedInt := 0
	if passed {
		passedInt = 1
	}
	if s.st == nil {
		return
	}
	if err := s.st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO scorer_evaluations (
			     id, factory_id, blueprint_run_id, stage_run_id, scorer_slug,
			     label_value, score, passed, rationale_blob_sha256, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			evalID, job.FactoryID, job.BlueprintRunID, nullStrVal(job.StageRunID), job.Scorer.Slug,
			label, score, passedInt, nullStrVal(rationaleSHA), nowMS,
		)
		return err
	}); err != nil {
		return
	}

	s.emitEvent("scorer.evaluated", map[string]any{
		"id":               evalID,
		"factory_id":       job.FactoryID,
		"blueprint_run_id": job.BlueprintRunID,
		"stage_run_id":     job.StageRunID,
		"scorer_slug":      job.Scorer.Slug,
		"label_value":      label,
		"score":            score,
		"passed":           passed,
	})
}

func (s *Service) evalScorerViaRunner(ctx context.Context, job ScorerEvalInput) (ScorerEvalOutput, error) {
	wsDir := strings.TrimSpace(job.WorkspaceDir)
	if wsDir == "" && s.st != nil {
		wsDir = s.st.DataDir()
	}
	prompt := fmt.Sprintf(
		"Evaluate stage %q output using rubric below and respond ONLY with JSON "+
			"{\"label_value\":...,\"score\":0.0..1.0,\"rationale\":...}.\n\nRubric:\n%s\n\nOutput:\n%s",
		job.StageKey, job.Scorer.Rubric, job.OutputJSON,
	)
	res, err := s.runners.ExecStage(ctx, runnerhost.StageExecRequest{
		FactoryID:    job.FactoryID,
		RunID:        job.BlueprintRunID,
		StageRunID:   model.NewUUIDv7(),
		WorkspaceDir: wsDir,
		Model:        job.Scorer.Model,
		RunnerID:     job.Scorer.Runner,
		Prompt:       prompt,
		ReadOnly:     true,
		SandboxTier:  runnerhost.TierLocalRepo,
	})
	if err != nil {
		return ScorerEvalOutput{}, err
	}
	var parsed ScorerEvalOutput
	if err := json.Unmarshal([]byte(strings.TrimSpace(res.Output)), &parsed); err != nil {
		return ScorerEvalOutput{}, fmt.Errorf("decode scorer judge json: %w", err)
	}
	return parsed, nil
}

func normalizeScorerOutcome(sc *blueprint.CompiledScorer, out ScorerEvalOutput) (string, float64) {
	label := strings.TrimSpace(out.LabelValue)
	score := out.Score
	for _, lbl := range sc.Labels {
		if strings.EqualFold(lbl.Value, label) {
			label = lbl.Value
			if score == 0 && lbl.Score > 0 {
				score = lbl.Score
			}
			break
		}
	}
	if label == "" {
		if len(sc.Labels) > 0 {
			label = sc.Labels[0].Value
		} else {
			label = "scored"
		}
	}
	if math.IsNaN(score) || math.IsInf(score, 0) || score < 0 {
		score = 0
	}
	if score > 1 {
		score = 1
	}
	return label, score
}
