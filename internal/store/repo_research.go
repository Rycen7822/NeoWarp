package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/Rycen7822/NeoWarp/internal/domain"
)

// CreateResearchSpec inserts a reproducible Vibe Research ExperimentSpec.
// Bare dirty_patch snapshots are explicitly rejected.
func (s *Store) CreateResearchSpec(ctx context.Context, sp ResearchSpecRecord) error {
	if strings.TrimSpace(sp.SpecID) == "" || strings.TrimSpace(sp.GoalID) == "" ||
		strings.TrimSpace(sp.QuestionID) == "" || strings.TrimSpace(sp.QuestionText) == "" ||
		strings.TrimSpace(sp.HypothesisID) == "" || strings.TrimSpace(sp.HypothesisStatement) == "" ||
		strings.TrimSpace(sp.ControlledVariable) == "" ||
		strings.TrimSpace(sp.FalsificationCriteria) == "" ||
		strings.TrimSpace(sp.StopRule) == "" {
		return fmt.Errorf("%w: required research_spec fields missing", ErrInvalidArgument)
	}
	if sp.SnapshotMode == domain.SnapshotDirtyPatch {
		return domain.ErrDirtyPatchRejected
	}
	if sp.SnapshotMode != domain.SnapshotCleanWorktree && sp.SnapshotMode != domain.SnapshotExpRef {
		return fmt.Errorf("%w: invalid snapshot_mode %q", domain.ErrInvalidSnapshotRef, sp.SnapshotMode)
	}
	if strings.TrimSpace(sp.SnapshotRef) == "" {
		return fmt.Errorf("%w: snapshot_ref is required", domain.ErrInvalidSnapshotRef)
	}
	if err := sp.Env.Validate(); err != nil {
		return err
	}
	for _, ds := range sp.Datasets {
		if err := ds.Validate(); err != nil {
			return err
		}
	}

	envBytes, err := json.Marshal(sp.Env)
	if err != nil {
		return fmt.Errorf("marshal env_fingerprint: %w", err)
	}
	dsJSON, err := marshalJSONSlice(sp.Datasets)
	if err != nil {
		return fmt.Errorf("marshal dataset_refs: %w", err)
	}
	policy := sp.CheckpointPolicy
	if policy == "" {
		policy = domain.CheckpointBestAndLast
	}
	specVer := sp.SpecVersion
	if specVer == 0 {
		specVer = 1
	}
	if specVer < 1 {
		return fmt.Errorf("%w: spec_version must be >= 1", ErrInvalidArgument)
	}
	createdAt := formatTimeOrNow(sp.CreatedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO research_specs (
				spec_id, goal_id, question_id, question_text, hypothesis_id,
				hypothesis_statement, baseline_ref, controlled_variable,
				falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
				env_fingerprint_json, dataset_refs_json, checkpoint_policy,
				spec_version, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			sp.SpecID, sp.GoalID, sp.QuestionID, sp.QuestionText, sp.HypothesisID,
			sp.HypothesisStatement, sp.BaselineRef, sp.ControlledVariable,
			sp.FalsificationCriteria, sp.StopRule, string(sp.SnapshotMode), sp.SnapshotRef,
			string(envBytes), dsJSON, policy, specVer, createdAt,
		)
		return execErr
	})
}

func (s *Store) GetResearchSpec(ctx context.Context, specID string) (ResearchSpecRecord, error) {
	return queryOne(ctx, s, selectResearchSpecSQL+` WHERE spec_id = ?`, scanResearchSpec, specID)
}

const selectResearchSpecSQL = `
	SELECT spec_id, goal_id, question_id, question_text, hypothesis_id,
	       hypothesis_statement, baseline_ref, controlled_variable,
	       falsification_criteria, stop_rule, snapshot_mode, snapshot_ref,
	       env_fingerprint_json, dataset_refs_json, checkpoint_policy,
	       spec_version, created_at
	FROM research_specs`

func scanResearchSpec(sc rowScanner) (ResearchSpecRecord, error) {
	var sp ResearchSpecRecord
	var mode, envRaw, dsRaw, createdRaw string
	err := sc.Scan(
		&sp.SpecID, &sp.GoalID, &sp.QuestionID, &sp.QuestionText, &sp.HypothesisID,
		&sp.HypothesisStatement, &sp.BaselineRef, &sp.ControlledVariable,
		&sp.FalsificationCriteria, &sp.StopRule, &mode, &sp.SnapshotRef,
		&envRaw, &dsRaw, &sp.CheckpointPolicy, &sp.SpecVersion, &createdRaw,
	)
	if err != nil {
		return ResearchSpecRecord{}, err
	}
	sp.SnapshotMode = domain.SnapshotMode(mode)
	if err := unmarshalEnvFingerprint(envRaw, &sp.Env); err != nil {
		return ResearchSpecRecord{}, fmt.Errorf("unmarshal env_fingerprint: %w", err)
	}
	if sp.Datasets, err = unmarshalJSONSlice[domain.DatasetRef](dsRaw); err != nil {
		return ResearchSpecRecord{}, fmt.Errorf("unmarshal dataset_refs: %w", err)
	}
	if sp.CreatedAt, err = parseTime(createdRaw); err != nil {
		return ResearchSpecRecord{}, err
	}
	return sp, nil
}

// CreateResearchRun inserts a permanent research run provenance record.
func (s *Store) CreateResearchRun(ctx context.Context, r ResearchRunRecord) error {
	if strings.TrimSpace(r.RunID) == "" || strings.TrimSpace(r.SpecID) == "" ||
		strings.TrimSpace(r.SnapshotRef) == "" {
		return fmt.Errorf("%w: run_id, spec_id, snapshot_ref are required", ErrInvalidArgument)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: invalid research run status %q", ErrInvalidArgument, r.Status)
	}
	if err := r.Env.Validate(); err != nil {
		return err
	}
	for _, f := range r.AnomalyFlags {
		if !f.Valid() {
			return fmt.Errorf("%w: invalid anomaly flag %q", ErrInvalidArgument, f)
		}
	}
	envBytes, err := json.Marshal(r.Env)
	if err != nil {
		return fmt.Errorf("marshal env_fingerprint: %w", err)
	}
	flagsJSON, err := marshalJSONSlice(r.AnomalyFlags)
	if err != nil {
		return fmt.Errorf("marshal anomaly_flags: %w", err)
	}
	startedAt := formatTimeOrNow(r.StartedAt, s.now)

	return s.withWriterTx(ctx, func(tx *sql.Tx) error {
		_, execErr := tx.ExecContext(ctx, `
			INSERT INTO research_runs (
				run_id, spec_id, task_id, status, is_baseline, snapshot_ref,
				env_fingerprint_json, exit_code, anomaly_flags_json,
				conclusion_id, conclusion_artifact_id, experimental_observation,
				model_interpretation, reproduce_command, started_at, finished_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			r.RunID, r.SpecID, nullableString(r.TaskID), string(r.Status),
			boolToInt(r.IsBaseline), r.SnapshotRef, string(envBytes),
			nullableInt(r.ExitCode), flagsJSON, r.ConclusionID,
			nullableString(r.ConclusionArtifactID), r.ExperimentalObservation,
			r.ModelInterpretation, r.ReproduceCommand, startedAt,
			formatTimePtr(r.FinishedAt),
		)
		return execErr
	})
}

func (s *Store) GetResearchRun(ctx context.Context, runID string) (ResearchRunRecord, error) {
	return queryOne(ctx, s, selectResearchRunSQL+` WHERE run_id = ?`, scanResearchRun, runID)
}

// RecordResearchConclusion binds a conclusion, referenced artifact, and
// strictly separate experimental_observation and model_interpretation onto a run.
func (s *Store) RecordResearchConclusion(
	ctx context.Context,
	runID, conclusionID, artifactID, observation, interpretation string,
) error {
	if strings.TrimSpace(runID) == "" || strings.TrimSpace(conclusionID) == "" ||
		strings.TrimSpace(artifactID) == "" {
		return fmt.Errorf("%w: run_id, conclusion_id, and artifact_id are required",
			ErrInvalidArgument)
	}
	if strings.TrimSpace(observation) == "" || strings.TrimSpace(interpretation) == "" {
		return fmt.Errorf("%w: experimental_observation and model_interpretation are required",
			domain.ErrInvalidConclusion)
	}
	return s.execRequireRow(ctx, `
		UPDATE research_runs
		SET conclusion_id = ?, conclusion_artifact_id = ?,
		    experimental_observation = ?, model_interpretation = ?
		WHERE run_id = ?`,
		conclusionID, artifactID, observation, interpretation, runID,
	)
}

const selectResearchRunSQL = `
	SELECT run_id, spec_id, task_id, status, is_baseline, snapshot_ref,
	       env_fingerprint_json, exit_code, anomaly_flags_json,
	       conclusion_id, conclusion_artifact_id, experimental_observation,
	       model_interpretation, reproduce_command, started_at, finished_at
	FROM research_runs`

func scanResearchRun(sc rowScanner) (ResearchRunRecord, error) {
	var r ResearchRunRecord
	var taskID, concArtifactID sql.NullString
	var exitCode sql.NullInt64
	var status, envRaw, flagsRaw, startedRaw, finishedRaw string
	var isBaseline int
	err := sc.Scan(
		&r.RunID, &r.SpecID, &taskID, &status, &isBaseline, &r.SnapshotRef,
		&envRaw, &exitCode, &flagsRaw, &r.ConclusionID, &concArtifactID,
		&r.ExperimentalObservation, &r.ModelInterpretation, &r.ReproduceCommand,
		&startedRaw, &finishedRaw,
	)
	if err != nil {
		return ResearchRunRecord{}, err
	}
	r.TaskID = taskID.String
	r.ConclusionArtifactID = concArtifactID.String
	r.Status = domain.ResearchRunStatus(status)
	r.IsBaseline = isBaseline != 0
	r.ExitCode = intPtrFromNull(exitCode)
	if err := unmarshalEnvFingerprint(envRaw, &r.Env); err != nil {
		return ResearchRunRecord{}, fmt.Errorf("unmarshal run env_fingerprint: %w", err)
	}
	if r.AnomalyFlags, err = unmarshalJSONSlice[domain.AnomalyFlag](flagsRaw); err != nil {
		return ResearchRunRecord{}, fmt.Errorf("unmarshal anomaly_flags: %w", err)
	}
	if r.StartedAt, err = parseTime(startedRaw); err != nil {
		return ResearchRunRecord{}, err
	}
	if r.FinishedAt, err = parseTimePtr(finishedRaw); err != nil {
		return ResearchRunRecord{}, err
	}
	return r, nil
}

// RecordMetricsBatch inserts a batch of structured metrics inside a single write tx.
func (s *Store) RecordMetricsBatch(ctx context.Context, items []MetricRecord) ([]MetricRecord, error) {
	if len(items) == 0 {
		return nil, nil
	}
	out := make([]MetricRecord, len(items))
	now := s.now()

	err := s.withWriterTx(ctx, func(tx *sql.Tx) error {
		stmt, prepErr := tx.PrepareContext(ctx, `
			INSERT INTO metrics (
				run_id, artifact_id, name, step, value, is_nan, unit, source, recorded_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
		if prepErr != nil {
			return prepErr
		}
		defer stmt.Close()

		for i, item := range items {
			nonFinite := item.IsNaN || math.IsNaN(item.Value) || math.IsInf(item.Value, 0)
			if nonFinite {
				item.IsNaN = true
				item.Value = 0
			}
			if err := item.MetricSample.Validate(); err != nil {
				return err
			}
			var val sql.NullFloat64
			if !item.IsNaN {
				val = sql.NullFloat64{Float64: item.Value, Valid: true}
			}
			recStr := formatTimeOrDefault(item.RecordedAt, now)
			res, execErr := stmt.ExecContext(ctx,
				item.RunID, nullableString(item.ArtifactID), item.Name, item.Step,
				val, boolToInt(item.IsNaN), item.Unit, string(item.Source), recStr,
			)
			if execErr != nil {
				return fmt.Errorf("insert metric[%d]: %w", i, execErr)
			}
			id, idErr := res.LastInsertId()
			if idErr != nil {
				return idErr
			}
			ts, parseErr := parseTime(recStr)
			if parseErr != nil {
				return parseErr
			}
			item.MetricID = id
			item.RecordedAt = ts
			out[i] = item
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

const selectMetricSQL = `
	SELECT metric_id, run_id, artifact_id, name, step, value, is_nan, unit, source, recorded_at
	FROM metrics`

func (s *Store) ListMetrics(ctx context.Context, filter MetricFilter) ([]MetricRecord, error) {
	var conds []string
	var args []any
	if filter.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, filter.RunID)
	}
	if filter.Name != "" {
		conds = append(conds, "name = ?")
		args = append(args, filter.Name)
	}
	if filter.Source != "" {
		conds = append(conds, "source = ?")
		args = append(args, string(filter.Source))
	}
	if filter.MinStep != nil {
		conds = append(conds, "step >= ?")
		args = append(args, *filter.MinStep)
	}
	if filter.MaxStep != nil {
		conds = append(conds, "step <= ?")
		args = append(args, *filter.MaxStep)
	}
	query, args := buildFilteredQuery(selectMetricSQL, conds, "step ASC, metric_id ASC", filter.Limit, args)
	return queryAll(ctx, s, "list metrics", query, scanMetric, args...)
}

func scanMetric(sc rowScanner) (MetricRecord, error) {
	var m MetricRecord
	var artID sql.NullString
	var val sql.NullFloat64
	var isNaN int
	var source, recRaw string
	err := sc.Scan(
		&m.MetricID, &m.RunID, &artID, &m.Name, &m.Step,
		&val, &isNaN, &m.Unit, &source, &recRaw,
	)
	if err != nil {
		return MetricRecord{}, err
	}
	m.ArtifactID = artID.String
	m.IsNaN = isNaN != 0
	if val.Valid && !m.IsNaN {
		m.Value = val.Float64
	}
	m.Source = domain.MetricSource(source)
	if m.RecordedAt, err = parseTime(recRaw); err != nil {
		return MetricRecord{}, err
	}
	return m, nil
}

func unmarshalEnvFingerprint(raw string, dst *domain.EnvFingerprint) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return nil
	}
	return json.Unmarshal([]byte(trimmed), dst)
}
