package postgres

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// ExportFormat controls whether exported row data uses PG17 COPY or batched INSERT statements.
type ExportFormat string

const (
	FormatCopy   ExportFormat = "copy"
	FormatInsert ExportFormat = "insert"
)

// ExportOptions configures the SQLite-to-PostgreSQL 17 escape migration exporter.
type ExportOptions struct {
	Store        *store.Store
	SourceDBPath string
	OutputPath   string
	ManifestPath string
	Writer       io.Writer
	Format       ExportFormat
	TempDir      string
}

// TableManifest records row count and deterministic SHA-256 verification digest for one table.
type TableManifest struct {
	Name     string `json:"name"`
	RowCount int64  `json:"row_count"`
	SHA256   string `json:"sha256"`
}

// ExportManifest summarizes a completed PostgreSQL 17 escape migration export.
type ExportManifest struct {
	SchemaVersion  int             `json:"schema_version"`
	TargetDialect  string          `json:"target_dialect"`
	Format         ExportFormat    `json:"format"`
	SnapshotSHA256 string          `json:"snapshot_sha256"`
	OutputSHA256   string          `json:"output_sha256"`
	OutputBytes    int64           `json:"output_bytes"`
	TotalTables    int             `json:"total_tables"`
	TotalRows      int64           `json:"total_rows"`
	DurationMS     int64           `json:"duration_ms"`
	Tables         []TableManifest `json:"tables"`
}

type tableExportSpec struct {
	name    string
	orderBy string
}

var topologicalTables = []tableExportSpec{
	{name: "factories", orderBy: "id"},
	{name: "projects", orderBy: "id"},
	{name: "agents", orderBy: "id"},
	{name: "controller_instances", orderBy: "epoch"},
	{name: "blueprint_definitions", orderBy: "id"},
	{name: "issues", orderBy: "id"},
	{name: "blueprint_runs", orderBy: "id"},
	{name: "stage_runs", orderBy: "id"},
	{name: "agent_wakeup_requests", orderBy: "id"},
	{name: "agent_task_sessions", orderBy: "id"},
	{name: "budget_policies", orderBy: "id"},
	{name: "budget_reservations", orderBy: "id"},
	{name: "cost_events", orderBy: "id"},
	{name: "approvals", orderBy: "id"},
	{name: "budget_incidents", orderBy: "id"},
	{name: "budget_resume_claims", orderBy: "run_id"},
	{name: "automatic_run_brakes", orderBy: "factory_id"},
	{name: "watchdog_decisions", orderBy: "id"},
	{name: "activity_log", orderBy: "id"},
	{name: "stage_checkpoints", orderBy: "id"},
	{name: "effect_ledger", orderBy: "blueprint_run_id, stage_run_id, attempt_num, effect_kind"},
	{name: "event_claims", orderBy: "scope, claim_key"},
	{name: "pr_watches", orderBy: "id"},
	{name: "scorer_evaluations", orderBy: "id"},
}

// TopologicalTables returns the foreign-key topological order of all 24 exported tables.
func TopologicalTables() []string {
	out := make([]string, len(topologicalTables))
	for i, spec := range topologicalTables {
		out[i] = spec.name
	}
	return out
}

// PostgresDDL returns the complete deterministic PostgreSQL 17 DDL for all 24 control.db tables.
func PostgresDDL() string {
	return pg17SchemaDDL
}

// Export snapshots control.db via VACUUM INTO and emits deterministic PG17 DDL + data + manifest.
func Export(ctx context.Context, opts ExportOptions) (*ExportManifest, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if opts.Store == nil && strings.TrimSpace(opts.SourceDBPath) == "" {
		return nil, fmt.Errorf("%w: Store or SourceDBPath is required", store.ErrInvalidArgument)
	}
	if opts.Writer == nil && strings.TrimSpace(opts.OutputPath) == "" {
		return nil, fmt.Errorf("%w: OutputPath or Writer is required", store.ErrInvalidArgument)
	}
	format := opts.Format
	if format == "" {
		format = FormatCopy
	}
	if format != FormatCopy && format != FormatInsert {
		return nil, fmt.Errorf("%w: unsupported export format %q", store.ErrInvalidArgument, format)
	}

	start := time.Now()
	tmpDir := opts.TempDir
	createdTmpDir := false
	if strings.TrimSpace(tmpDir) == "" {
		d, err := os.MkdirTemp("", "neowarp-factory-pg-export-*")
		if err != nil {
			return nil, fmt.Errorf("create temp export dir: %w", err)
		}
		tmpDir = d
		createdTmpDir = true
	} else if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return nil, fmt.Errorf("create export temp dir: %w", err)
	}
	defer func() {
		if createdTmpDir {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	snapPath := filepath.Join(tmpDir, fmt.Sprintf("pg-escape-%s.db", model.NewUUIDv7()))
	defer func() {
		_ = os.Remove(snapPath)
		_ = os.Remove(snapPath + "-wal")
		_ = os.Remove(snapPath + "-shm")
	}()

	srcStore := opts.Store
	openedSrc := false
	if srcStore == nil {
		s, err := store.Open(ctx, store.OpenOptions{
			DBPath:         opts.SourceDBPath,
			LitestreamMode: true,
		})
		if err != nil {
			return nil, fmt.Errorf("open source store: %w", err)
		}
		srcStore = s
		openedSrc = true
	}
	snapRes, err := srcStore.BackupSnapshot(ctx, snapPath)
	if openedSrc {
		_ = srcStore.Close()
	}
	if err != nil {
		return nil, fmt.Errorf("vacuum snapshot for pg export: %w", err)
	}

	snapDB, err := store.OpenStandaloneDB(ctx, snapPath, store.StandaloneOptions{
		ReadOnly: true,
	})
	if err != nil {
		return nil, fmt.Errorf("open snapshot db: %w", err)
	}
	defer snapDB.Close()

	var schemaVer int
	if err := snapDB.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&schemaVer); err != nil {
		return nil, fmt.Errorf("read snapshot schema version: %w", err)
	}

	var outFile *os.File
	var targetWriter io.Writer
	if opts.Writer != nil {
		targetWriter = opts.Writer
	} else {
		absOut, err := filepath.Abs(opts.OutputPath)
		if err != nil {
			return nil, fmt.Errorf("resolve output path: %w", err)
		}
		if err := os.MkdirAll(filepath.Dir(absOut), 0o700); err != nil {
			return nil, fmt.Errorf("create output dir: %w", err)
		}
		f, err := os.OpenFile(absOut, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return nil, fmt.Errorf("create output sql: %w", err)
		}
		outFile = f
		targetWriter = f
		defer func() {
			if outFile != nil {
				_ = outFile.Close()
			}
		}()
	}

	hasher := sha256.New()
	cw := &countingWriter{w: io.MultiWriter(targetWriter, hasher)}
	bw := bufio.NewWriterSize(cw, 64*1024)

	header := "BEGIN;\nSET CONSTRAINTS ALL DEFERRED;\n\n" + pg17SchemaDDL + "\n"
	if _, err := bw.WriteString(header); err != nil {
		return nil, fmt.Errorf("write pg17 ddl: %w", err)
	}

	tablesManifest := make([]TableManifest, 0, len(topologicalTables))
	var totalRows int64
	for _, spec := range topologicalTables {
		tm, err := exportSingleTable(ctx, snapDB, spec, format, bw)
		if err != nil {
			return nil, fmt.Errorf("export table %s: %w", spec.name, err)
		}
		tablesManifest = append(tablesManifest, tm)
		totalRows += tm.RowCount
	}

	footer := `
SELECT setval(
    pg_get_serial_sequence('controller_instances', 'epoch'),
    COALESCE((SELECT MAX(epoch) FROM controller_instances), 1),
    (SELECT COUNT(*) > 0 FROM controller_instances)
);
SELECT setval(
    pg_get_serial_sequence('activity_log', 'id'),
    COALESCE((SELECT MAX(id) FROM activity_log), 1),
    (SELECT COUNT(*) > 0 FROM activity_log)
);
COMMIT;
`
	if _, err := bw.WriteString(footer); err != nil {
		return nil, fmt.Errorf("write pg17 footer: %w", err)
	}
	if err := bw.Flush(); err != nil {
		return nil, fmt.Errorf("flush pg17 output: %w", err)
	}
	if outFile != nil {
		if err := outFile.Sync(); err != nil {
			return nil, fmt.Errorf("sync output sql: %w", err)
		}
		if err := outFile.Close(); err != nil {
			return nil, fmt.Errorf("close output sql: %w", err)
		}
		outFile = nil
	}

	manifest := &ExportManifest{
		SchemaVersion:  schemaVer,
		TargetDialect:  "postgresql-17",
		Format:         format,
		SnapshotSHA256: snapRes.SHA256,
		OutputSHA256:   hex.EncodeToString(hasher.Sum(nil)),
		OutputBytes:    cw.n,
		TotalTables:    len(tablesManifest),
		TotalRows:      totalRows,
		DurationMS:     time.Since(start).Milliseconds(),
		Tables:         tablesManifest,
	}

	manifestPath := strings.TrimSpace(opts.ManifestPath)
	if manifestPath == "" && strings.TrimSpace(opts.OutputPath) != "" {
		manifestPath = opts.OutputPath + ".manifest.json"
	}
	if manifestPath != "" {
		raw, err := json.MarshalIndent(manifest, "", "  ")
		if err != nil {
			return nil, fmt.Errorf("marshal export manifest: %w", err)
		}
		raw = append(raw, '\n')
		if err := os.WriteFile(manifestPath, raw, 0o600); err != nil {
			return nil, fmt.Errorf("write export manifest: %w", err)
		}
	}

	return manifest, nil
}

type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

type colInfo struct {
	name    string
	isJSONB bool
}

func exportSingleTable(
	ctx context.Context,
	q store.Querier,
	spec tableExportSpec,
	format ExportFormat,
	w *bufio.Writer,
) (TableManifest, error) {
	var tm TableManifest
	tm.Name = spec.name
	rowHasher := sha256.New()

	cols, err := loadTableColumns(ctx, q, spec.name)
	if err != nil {
		return TableManifest{}, err
	}
	if len(cols) == 0 {
		return TableManifest{}, fmt.Errorf("table %s has no columns", spec.name)
	}

	selectExprs := make([]string, len(cols))
	colNames := make([]string, len(cols))
	for i, c := range cols {
		colNames[i] = `"` + c.name + `"`
		if c.isJSONB {
			selectExprs[i] = fmt.Sprintf(`json("%s")`, c.name)
		} else {
			selectExprs[i] = `"` + c.name + `"`
		}
	}

	query := fmt.Sprintf(
		`SELECT %s FROM "%s" ORDER BY %s`,
		strings.Join(selectExprs, ", "),
		spec.name,
		spec.orderBy,
	)
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return TableManifest{}, fmt.Errorf("select %s: %w", spec.name, err)
	}
	defer rows.Close()

	colList := strings.Join(colNames, ", ")
	if format == FormatCopy {
		if _, err := fmt.Fprintf(w, "COPY \"%s\" (%s) FROM STDIN;\n", spec.name, colList); err != nil {
			return TableManifest{}, err
		}
	}

	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}

	var batch [][]string
	flushInsertBatch := func() error {
		if len(batch) == 0 {
			return nil
		}
		if _, err := fmt.Fprintf(w, "INSERT INTO \"%s\" (%s) VALUES\n", spec.name, colList); err != nil {
			return err
		}
		for idx, rowVals := range batch {
			suffix := ",\n"
			if idx == len(batch)-1 {
				suffix = ";\n"
			}
			if _, err := fmt.Fprintf(w, "  (%s)%s", strings.Join(rowVals, ", "), suffix); err != nil {
				return err
			}
		}
		batch = batch[:0]
		return nil
	}

	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return TableManifest{}, err
		}
		tm.RowCount++
		if format == FormatCopy {
			line := formatCopyRow(vals, cols)
			_, _ = rowHasher.Write([]byte(line))
			_, _ = rowHasher.Write([]byte{'\n'})
			if _, err := w.WriteString(line); err != nil {
				return TableManifest{}, err
			}
			if err := w.WriteByte('\n'); err != nil {
				return TableManifest{}, err
			}
		} else {
			encoded := formatInsertRow(vals, cols)
			_, _ = rowHasher.Write([]byte(strings.Join(encoded, "\x1f")))
			_, _ = rowHasher.Write([]byte{'\n'})
			batch = append(batch, encoded)
			if len(batch) >= 100 {
				if err := flushInsertBatch(); err != nil {
					return TableManifest{}, err
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return TableManifest{}, err
	}
	if format == FormatCopy {
		if _, err := w.WriteString("\\.\n\n"); err != nil {
			return TableManifest{}, err
		}
	} else if err := flushInsertBatch(); err != nil {
		return TableManifest{}, err
	}
	tm.SHA256 = hex.EncodeToString(rowHasher.Sum(nil))
	return tm, nil
}

func loadTableColumns(ctx context.Context, q store.Querier, table string) ([]colInfo, error) {
	rows, err := q.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info("%s");`, table))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cols []colInfo
	for rows.Next() {
		var (
			cid     int
			name    string
			typ     string
			notNull int
			defVal  any
			pk      int
		)
		if err := rows.Scan(&cid, &name, &typ, &notNull, &defVal, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, colInfo{
			name:    name,
			isJSONB: strings.HasSuffix(name, "_jsonb"),
		})
	}
	return cols, rows.Err()
}

func formatCopyRow(vals []any, cols []colInfo) string {
	fields := make([]string, len(vals))
	for i, v := range vals {
		if v == nil {
			fields[i] = `\N`
			continue
		}
		fields[i] = escapeCopyField(stringifyValue(v, cols[i].isJSONB))
	}
	return strings.Join(fields, "\t")
}

func formatInsertRow(vals []any, cols []colInfo) []string {
	out := make([]string, len(vals))
	for i, v := range vals {
		if v == nil {
			out[i] = "NULL"
			continue
		}
		switch x := v.(type) {
		case int64:
			out[i] = strconv.FormatInt(x, 10)
		case float64:
			out[i] = strconv.FormatFloat(x, 'g', -1, 64)
		default:
			s := stringifyValue(v, cols[i].isJSONB)
			lit := "'" + strings.ReplaceAll(s, "'", "''") + "'"
			if cols[i].isJSONB {
				lit += "::jsonb"
			}
			out[i] = lit
		}
	}
	return out
}

func stringifyValue(v any, isJSONB bool) string {
	switch x := v.(type) {
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		return strconv.FormatFloat(x, 'g', -1, 64)
	case []byte:
		if isJSONB {
			return string(x)
		}
		return `\x` + hex.EncodeToString(x)
	case string:
		return x
	default:
		return fmt.Sprint(x)
	}
}

func escapeCopyField(s string) string {
	var sb strings.Builder
	sb.Grow(len(s))
	for i := range len(s) {
		switch s[i] {
		case '\\':
			sb.WriteString(`\\`)
		case '\t':
			sb.WriteString(`\t`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		default:
			sb.WriteByte(s[i])
		}
	}
	return sb.String()
}

const pg17SchemaDDL = `CREATE TABLE IF NOT EXISTS factories (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'paused', 'archived')),
    pause_reason TEXT,
    paused_at_ms BIGINT,
    stop_reason TEXT,
    stopped_at_ms BIGINT,
    control_epoch BIGINT NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    safety_preset_override TEXT NOT NULL DEFAULT '' CHECK (
        safety_preset_override IN ('', 'strict', 'balanced', 'permissive')
    ),
    allow_worker_approvals BIGINT NOT NULL DEFAULT 0 CHECK (allow_worker_approvals IN (0, 1)),
    cron_enabled BIGINT NOT NULL DEFAULT 0 CHECK (cron_enabled IN (0, 1)),
    webhook_enabled BIGINT NOT NULL DEFAULT 0 CHECK (webhook_enabled IN (0, 1)),
    issue_prefix TEXT NOT NULL UNIQUE,
    issue_counter BIGINT NOT NULL DEFAULT 0 CHECK (issue_counter >= 0),
    display_usd_budget_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (display_usd_budget_micro_cents >= 0),
    spend_month_utc TEXT,
    display_spent_monthly_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (display_spent_monthly_micro_cents >= 0),
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS projects (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    repo_url TEXT,
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('backlog', 'active', 'paused', 'archived')),
    pause_reason TEXT,
    paused_at_ms BIGINT,
    workspace_policy_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_projects_factory ON projects(factory_id);

CREATE TABLE IF NOT EXISTS agents (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    role TEXT NOT NULL DEFAULT 'engineer',
    status TEXT NOT NULL DEFAULT 'idle' CHECK (
        status IN ('idle', 'running', 'paused', 'terminated', 'pending_approval')
    ),
    lifecycle_state TEXT NOT NULL DEFAULT 'ready' CHECK (
        lifecycle_state IN (
            'pending_approval', 'provisioning', 'ready', 'terminating', 'cleaning_up', 'terminated', 'rejected'
        )
    ),
    lifecycle_holds_count BIGINT NOT NULL DEFAULT 0 CHECK (lifecycle_holds_count >= 0),
    adapter_type TEXT NOT NULL DEFAULT 'native_host',
    max_concurrent_runs BIGINT NOT NULL DEFAULT 1 CHECK (max_concurrent_runs BETWEEN 1 AND 50),
    max_daily_runs BIGINT CHECK (max_daily_runs IS NULL OR max_daily_runs >= 0),
    max_daily_cost_micro_cents BIGINT CHECK (max_daily_cost_micro_cents IS NULL OR max_daily_cost_micro_cents >= 0),
    adapter_config_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    runtime_config_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    pause_reason TEXT,
    paused_at_ms BIGINT,
    last_heartbeat_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_agents_factory_status ON agents(factory_id, status);

CREATE TABLE IF NOT EXISTS controller_instances (
    epoch BIGSERIAL PRIMARY KEY,
    boot_id TEXT NOT NULL UNIQUE,
    process_space TEXT NOT NULL,
    pid BIGINT NOT NULL CHECK (pid > 0),
    started_at_ms BIGINT NOT NULL,
    renewed_at_ms BIGINT NOT NULL,
    lease_expires_at_ms BIGINT NOT NULL,
    fenced_at_ms BIGINT,
    fenced_by_epoch BIGINT,
    stopped_at_ms BIGINT,
    draining_at_ms BIGINT,
    dispatching_at_ms BIGINT,
    dispatch_lease_expires_at_ms BIGINT,
    internal_url TEXT,
    process_role TEXT NOT NULL DEFAULT 'all' CHECK (process_role IN ('all', 'web', 'worker'))
);
CREATE INDEX IF NOT EXISTS idx_controller_instances_live
    ON controller_instances(lease_expires_at_ms)
    WHERE fenced_at_ms IS NULL AND stopped_at_ms IS NULL;

CREATE TABLE IF NOT EXISTS blueprint_definitions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    schema_version TEXT NOT NULL,
    content_sha256 TEXT NOT NULL,
    compiled_ir_jsonb JSONB NOT NULL,
    created_at_ms BIGINT NOT NULL,
    UNIQUE (factory_id, name, content_sha256)
);

CREATE TABLE IF NOT EXISTS issues (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    parent_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    identifier TEXT UNIQUE,
    title TEXT NOT NULL,
    title_norm TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'todo' CHECK (
        status IN ('backlog', 'todo', 'in_progress', 'in_review', 'blocked', 'done', 'cancelled')
    ),
    status_version BIGINT NOT NULL DEFAULT 0 CHECK (status_version >= 0),
    priority_rank BIGINT NOT NULL DEFAULT 2 CHECK (priority_rank BETWEEN 0 AND 4),
    origin_kind TEXT NOT NULL DEFAULT 'manual',
    origin_id TEXT,
    origin_fingerprint TEXT NOT NULL DEFAULT 'default',
    created_by_user_id TEXT,
    created_by_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    assignee_agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    assignee_user_id TEXT,
    checkout_run_id TEXT,
    execution_run_id TEXT,
    execution_locked_at_ms BIGINT,
    claim_epoch BIGINT NOT NULL DEFAULT 0 CHECK (claim_epoch >= 0),
    claim_lease_expires_at_ms BIGINT,
    execution_policy_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    execution_state_jsonb JSONB,
    unblock_descriptor_jsonb JSONB,
    blocked_transition_at_ms BIGINT,
    started_at_ms BIGINT,
    completed_at_ms BIGINT,
    cancelled_at_ms BIGINT,
    hidden_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS blueprint_runs (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    definition_id TEXT,
    blueprint_name TEXT NOT NULL,
    blueprint_version TEXT NOT NULL,
    blueprint_sha256 TEXT NOT NULL DEFAULT '',
    blueprint_snapshot_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    origin_dedup_key TEXT,
    forked_from_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    forked_from_checkpoint_id TEXT,
    superseded_by_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    control_epoch BIGINT NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    total_visits BIGINT NOT NULL DEFAULT 0 CHECK (total_visits >= 0),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'running', 'paused', 'waiting_human', 'waiting_gate', 'succeeded', 'failed', 'cancelled'
        )
    ),
    current_stage_key TEXT,
    dag_state_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    finished_at_ms BIGINT
);

CREATE TABLE IF NOT EXISTS stage_runs (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_key TEXT NOT NULL DEFAULT 'default',
    ordinal BIGINT NOT NULL DEFAULT 1 CHECK (ordinal >= 1),
    visit_num BIGINT NOT NULL DEFAULT 1 CHECK (visit_num >= 1),
    attempt_num BIGINT NOT NULL DEFAULT 1 CHECK (attempt_num >= 1),
    parent_stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE CASCADE,
    branch_index BIGINT,
    resumed_from_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    control_epoch BIGINT NOT NULL DEFAULT 0 CHECK (control_epoch >= 0),
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    wakeup_request_id TEXT,
    invocation_source TEXT NOT NULL DEFAULT 'on_demand',
    wake_reason TEXT,
    requested_by_user BIGINT NOT NULL DEFAULT 0 CHECK (requested_by_user IN (0, 1)),
    person_task BIGINT NOT NULL DEFAULT 0 CHECK (person_task IN (0, 1)),
    priority_rank BIGINT NOT NULL DEFAULT 2 CHECK (priority_rank BETWEEN 0 AND 4),
    readiness_rank BIGINT NOT NULL DEFAULT 0 CHECK (readiness_rank BETWEEN 0 AND 3),
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'scheduled_retry', 'running', 'waiting_gate', 'waiting_human',
            'pausing', 'succeeded', 'failed', 'timed_out', 'cancelled', 'interrupted'
        )
    ),
    outcome TEXT CHECK (outcome IS NULL OR outcome IN ('succeeded', 'partial_success', 'failed', 'cancelled')),
    stop_reason TEXT CHECK (
        stop_reason IS NULL OR stop_reason IN (
            'completed', 'token_capped', 'turn_capped', 'loop_capped',
            'budget_capped', 'timeout', 'user_cancelled', 'emergency_stop'
        )
    ),
    execution_stage TEXT,
    retry_of_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    scheduled_retry_at_ms BIGINT,
    scheduled_retry_attempt BIGINT NOT NULL DEFAULT 0 CHECK (scheduled_retry_attempt >= 0),
    scheduled_retry_reason TEXT,
    workspace_isolation TEXT NOT NULL DEFAULT 'worktree' CHECK (
        workspace_isolation IN ('local_repo', 'readonly_shared', 'worktree', 'container', 'cloud', 'microvm')
    ),
    workspace_path TEXT,
    git_base_sha TEXT,
    git_commit_sha TEXT,
    openhands_conversation_id TEXT,
    last_durable_seq BIGINT NOT NULL DEFAULT -1,
    controller_boot_id TEXT,
    controller_lease_expires_at_ms BIGINT,
    process_pid BIGINT,
    process_group_id BIGINT,
    process_started_at_ms BIGINT,
    process_host_hash TEXT,
    sandbox_id TEXT,
    cost_accounting_pending BIGINT NOT NULL DEFAULT 0 CHECK (cost_accounting_pending IN (0, 1)),
    cost_accounted_at_ms BIGINT,
    log_store TEXT NOT NULL DEFAULT 'local_ndjson',
    log_ref TEXT,
    log_bytes BIGINT NOT NULL DEFAULT 0 CHECK (log_bytes >= 0),
    log_sha256 TEXT,
    last_output_at_ms BIGINT,
    last_output_seq BIGINT NOT NULL DEFAULT 0 CHECK (last_output_seq >= 0),
    last_output_stream TEXT CHECK (last_output_stream IS NULL OR last_output_stream IN ('stdout', 'stderr', 'system')),
    last_output_bytes BIGINT NOT NULL DEFAULT 0 CHECK (last_output_bytes >= 0),
    session_id_before TEXT,
    session_id_after TEXT,
    context_snapshot_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    result_jsonb JSONB,
    error_code TEXT,
    error_message TEXT,
    exit_code BIGINT,
    started_at_ms BIGINT,
    finished_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS agent_wakeup_requests (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    source TEXT NOT NULL,
    trigger_detail TEXT,
    reason TEXT,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (
        status IN (
            'queued', 'deferred_issue_execution', 'claimed', 'coalesced',
            'completed', 'failed', 'cancelled', 'skipped', 'timed_out'
        )
    ),
    coalesced_count BIGINT NOT NULL DEFAULT 0 CHECK (coalesced_count >= 0),
    coalesced_into_wakeup_id TEXT REFERENCES agent_wakeup_requests(id) ON DELETE SET NULL,
    requested_by_actor_type TEXT CHECK (
        requested_by_actor_type IS NULL OR requested_by_actor_type IN ('user', 'agent', 'system')
    ),
    requested_by_actor_id TEXT,
    idempotency_key TEXT,
    run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    payload_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    error_message TEXT,
    requested_at_ms BIGINT NOT NULL,
    claimed_at_ms BIGINT,
    finished_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);

ALTER TABLE issues
    ADD CONSTRAINT fk_issues_checkout_run FOREIGN KEY (checkout_run_id)
    REFERENCES stage_runs(id) ON DELETE SET NULL DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE issues
    ADD CONSTRAINT fk_issues_execution_run FOREIGN KEY (execution_run_id)
    REFERENCES stage_runs(id) ON DELETE SET NULL DEFERRABLE INITIALLY DEFERRED;
ALTER TABLE stage_runs
    ADD CONSTRAINT fk_stage_runs_wakeup FOREIGN KEY (wakeup_request_id)
    REFERENCES agent_wakeup_requests(id) ON DELETE SET NULL DEFERRABLE INITIALLY DEFERRED;

CREATE TABLE IF NOT EXISTS agent_task_sessions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    adapter_type TEXT NOT NULL,
    task_key TEXT NOT NULL,
    config_fingerprint TEXT NOT NULL,
    credential_identity TEXT,
    session_display_id TEXT,
    session_params_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    last_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    last_error TEXT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    UNIQUE (factory_id, agent_id, adapter_type, task_key)
);

CREATE TABLE IF NOT EXISTS budget_policies (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    scope_type TEXT NOT NULL CHECK (scope_type IN ('factory', 'project', 'agent')),
    scope_id TEXT NOT NULL,
    window_kind TEXT NOT NULL CHECK (window_kind IN ('calendar_month_utc', 'rolling_24h', 'lifetime')),
    weighted_tokens_limit BIGINT NOT NULL DEFAULT 0 CHECK (weighted_tokens_limit >= 0),
    turns_limit BIGINT NOT NULL DEFAULT 0 CHECK (turns_limit >= 0),
    default_reserve_weighted_tokens BIGINT NOT NULL DEFAULT 0 CHECK (default_reserve_weighted_tokens >= 0),
    default_reserve_turns BIGINT NOT NULL DEFAULT 1 CHECK (default_reserve_turns >= 0),
    display_usd_budget_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (display_usd_budget_micro_cents >= 0),
    warn_percent BIGINT NOT NULL DEFAULT 80 CHECK (warn_percent BETWEEN 1 AND 99),
    hard_stop_enabled BIGINT NOT NULL DEFAULT 1 CHECK (hard_stop_enabled IN (0, 1)),
    notify_enabled BIGINT NOT NULL DEFAULT 1 CHECK (notify_enabled IN (0, 1)),
    is_active BIGINT NOT NULL DEFAULT 1 CHECK (is_active IN (0, 1)),
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    UNIQUE (factory_id, scope_type, scope_id, window_kind)
);

CREATE TABLE IF NOT EXISTS budget_reservations (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    agent_id TEXT NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    weighted_tokens_held BIGINT NOT NULL DEFAULT 0 CHECK (weighted_tokens_held >= 0),
    turns_held BIGINT NOT NULL DEFAULT 1 CHECK (turns_held >= 0),
    settled_weighted_tokens BIGINT CHECK (settled_weighted_tokens IS NULL OR settled_weighted_tokens >= 0),
    settled_turns BIGINT CHECK (settled_turns IS NULL OR settled_turns >= 0),
    display_cost_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (display_cost_micro_cents >= 0),
    state TEXT NOT NULL DEFAULT 'held' CHECK (state IN ('held', 'settled', 'released')),
    provider_started_at_ms BIGINT,
    settled_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    UNIQUE (factory_id, run_id)
);

CREATE TABLE IF NOT EXISTS cost_events (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    agent_id TEXT REFERENCES agents(id) ON DELETE SET NULL,
    project_id TEXT REFERENCES projects(id) ON DELETE SET NULL,
    issue_id TEXT REFERENCES issues(id) ON DELETE SET NULL,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    idempotency_key TEXT,
    provider TEXT NOT NULL,
    model TEXT NOT NULL,
    cost_status TEXT NOT NULL DEFAULT 'unpriced' CHECK (cost_status IN ('exact', 'estimated', 'unpriced')),
    input_tokens BIGINT NOT NULL DEFAULT 0 CHECK (input_tokens >= 0),
    cached_input_tokens BIGINT NOT NULL DEFAULT 0 CHECK (cached_input_tokens >= 0),
    output_tokens BIGINT NOT NULL DEFAULT 0 CHECK (output_tokens >= 0),
    weighted_tokens BIGINT NOT NULL DEFAULT 0 CHECK (weighted_tokens >= 0),
    turns_delta BIGINT NOT NULL DEFAULT 0 CHECK (turns_delta >= 0),
    cost_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (cost_micro_cents >= 0),
    occurred_at_ms BIGINT NOT NULL,
    created_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS approvals (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE CASCADE,
    gate_name TEXT,
    type TEXT NOT NULL CHECK (
        type IN (
            'budget_override_required', 'blueprint_human_gate',
            'tool_confirmation', 'high_risk_action', 'deploy_gate'
        )
    ),
    risk_level TEXT NOT NULL DEFAULT 'L3' CHECK (risk_level IN ('L1', 'L2', 'L3')),
    status TEXT NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'approved', 'rejected', 'expired')),
    required_quorum BIGINT NOT NULL DEFAULT 1 CHECK (required_quorum >= 1),
    records_jsonb JSONB NOT NULL DEFAULT '[]'::jsonb,
    default_choice TEXT,
    on_timeout TEXT CHECK (on_timeout IS NULL OR on_timeout IN ('fail', 'default_choice', 'escalate')),
    expires_at_ms BIGINT,
    payload_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    decision_channel TEXT CHECK (decision_channel IS NULL OR decision_channel IN ('desktop', 'feishu', 'bot')),
    decision_note TEXT,
    decided_by_user_id TEXT,
    decided_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL,
    CHECK (risk_level <> 'L3' OR decision_channel IS NULL OR decision_channel <> 'bot')
);

CREATE TABLE IF NOT EXISTS budget_incidents (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    policy_id TEXT NOT NULL REFERENCES budget_policies(id) ON DELETE CASCADE,
    scope_type TEXT NOT NULL,
    scope_id TEXT NOT NULL,
    metric TEXT NOT NULL DEFAULT 'weighted_tokens' CHECK (metric IN ('weighted_tokens', 'turns')),
    window_start_ms BIGINT NOT NULL,
    window_end_ms BIGINT NOT NULL,
    threshold_type TEXT NOT NULL CHECK (threshold_type IN ('soft', 'hard')),
    amount_limit BIGINT NOT NULL CHECK (amount_limit >= 0),
    amount_observed BIGINT NOT NULL CHECK (amount_observed >= 0),
    status TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'dismissed')),
    approval_id TEXT REFERENCES approvals(id) ON DELETE SET NULL,
    resolved_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL,
    updated_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS budget_resume_claims (
    run_id TEXT PRIMARY KEY REFERENCES stage_runs(id) ON DELETE CASCADE,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    incident_id TEXT NOT NULL REFERENCES budget_incidents(id) ON DELETE CASCADE,
    actor_user_id TEXT NOT NULL,
    state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'claimed', 'settled')),
    claimed_at_ms BIGINT,
    settled_at_ms BIGINT,
    created_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS automatic_run_brakes (
    factory_id TEXT PRIMARY KEY REFERENCES factories(id) ON DELETE CASCADE,
    state TEXT NOT NULL DEFAULT 'closed' CHECK (state IN ('closed', 'open', 'half_open')),
    reason_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    state_changed_at_ms BIGINT NOT NULL,
    opened_at_ms BIGINT,
    next_probe_at_ms BIGINT,
    probe_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    probe_successes BIGINT NOT NULL DEFAULT 0 CHECK (probe_successes >= 0),
    release_window_started_at_ms BIGINT,
    release_window_starts BIGINT NOT NULL DEFAULT 0 CHECK (release_window_starts >= 0),
    next_creation_at_ms BIGINT,
    updated_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS watchdog_decisions (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    decision TEXT NOT NULL CHECK (decision IN ('continue_snooze', 'dismiss_false_positive', 'terminate')),
    snoozed_until_ms BIGINT,
    reason TEXT,
    actor_user_id TEXT,
    created_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS activity_log (
    id BIGSERIAL PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    actor_type TEXT NOT NULL CHECK (actor_type IN ('user', 'agent', 'system')),
    actor_id TEXT NOT NULL,
    agent_id TEXT,
    run_id TEXT,
    action TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    entity_id TEXT NOT NULL,
    details_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS stage_checkpoints (
    id TEXT PRIMARY KEY,
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    next_stage_key TEXT,
    outcome TEXT NOT NULL CHECK (outcome IN ('succeeded', 'partial_success', 'failed', 'cancelled')),
    output_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    context_snapshot_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    git_commit_sha TEXT,
    diff_blob_sha256 TEXT,
    failure_signatures_jsonb JSONB NOT NULL DEFAULT '[]'::jsonb,
    cost_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (cost_micro_cents >= 0),
    created_at_ms BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS effect_ledger (
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT NOT NULL REFERENCES stage_runs(id) ON DELETE CASCADE,
    attempt_num BIGINT NOT NULL CHECK (attempt_num >= 1),
    effect_kind TEXT NOT NULL,
    result_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at_ms BIGINT NOT NULL,
    PRIMARY KEY (blueprint_run_id, stage_run_id, attempt_num, effect_kind)
);

CREATE TABLE IF NOT EXISTS event_claims (
    scope TEXT NOT NULL,
    claim_key TEXT NOT NULL,
    claimed_at_ms BIGINT NOT NULL,
    expires_at_ms BIGINT NOT NULL,
    PRIMARY KEY (scope, claim_key)
);

CREATE TABLE IF NOT EXISTS pr_watches (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT REFERENCES blueprint_runs(id) ON DELETE SET NULL,
    repo TEXT NOT NULL,
    pr_number BIGINT NOT NULL CHECK (pr_number > 0),
    head_sha TEXT NOT NULL,
    attention_key TEXT,
    consecutive_fix_pushes BIGINT NOT NULL DEFAULT 0 CHECK (consecutive_fix_pushes >= 0),
    retries_for_head BIGINT NOT NULL DEFAULT 0 CHECK (retries_for_head >= 0),
    auto_review_spend_micro_cents BIGINT NOT NULL DEFAULT 0 CHECK (auto_review_spend_micro_cents >= 0),
    first_seen_at_ms BIGINT NOT NULL,
    last_checked_at_ms BIGINT NOT NULL,
    state_jsonb JSONB NOT NULL DEFAULT '{}'::jsonb,
    UNIQUE (factory_id, repo, pr_number)
);

CREATE TABLE IF NOT EXISTS scorer_evaluations (
    id TEXT PRIMARY KEY,
    factory_id TEXT NOT NULL REFERENCES factories(id) ON DELETE CASCADE,
    blueprint_run_id TEXT NOT NULL REFERENCES blueprint_runs(id) ON DELETE CASCADE,
    stage_run_id TEXT REFERENCES stage_runs(id) ON DELETE SET NULL,
    scorer_slug TEXT NOT NULL,
    label_value TEXT NOT NULL,
    score DOUBLE PRECISION NOT NULL CHECK (score >= 0.0 AND score <= 1.0),
    passed BIGINT NOT NULL CHECK (passed IN (0, 1)),
    rationale_blob_sha256 TEXT,
    created_at_ms BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_issues_factory_status ON issues(factory_id, status, updated_at_ms DESC);
CREATE INDEX IF NOT EXISTS idx_issues_ready_pool ON issues(factory_id, priority_rank, created_at_ms)
    WHERE status = 'todo' AND assignee_agent_id IS NULL AND assignee_user_id IS NULL AND hidden_at_ms IS NULL;
CREATE INDEX IF NOT EXISTS idx_stage_runs_agent_running ON stage_runs(factory_id, agent_id)
    WHERE status IN ('running', 'pausing');
CREATE INDEX IF NOT EXISTS idx_stage_runs_silence_scan ON stage_runs(factory_id, last_output_at_ms)
    WHERE status = 'running';
CREATE UNIQUE INDEX IF NOT EXISTS uq_budget_incidents_open
    ON budget_incidents(policy_id, metric, window_start_ms, threshold_type) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS idx_approvals_pending ON approvals(factory_id, type, created_at_ms) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS idx_event_claims_expiry ON event_claims(expires_at_ms);
CREATE INDEX IF NOT EXISTS idx_scorer_evals_run ON scorer_evaluations(blueprint_run_id, scorer_slug);
`
