package checkpoint

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

type cpFixture struct {
	st             *store.Store
	cas            *store.CASStore
	factoryID      string
	agentID        string
	blueprintRunID string
	stageRunID     string
	repoDir        string
}

func newCheckpointFixture(t *testing.T) *cpFixture {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.Open(ctx, store.OpenOptions{
		DataDir:        dataDir,
		LitestreamMode: true,
	})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() {
		if err := st.Close(); err != nil {
			t.Errorf("close store: %v", err)
		}
	})

	repoDir := t.TempDir()
	if _, err := runGit(ctx, repoDir, "init", "-q"); err != nil {
		t.Fatalf("git init: %v", err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("seed\n"), 0o600); err != nil {
		t.Fatalf("write seed file: %v", err)
	}
	if _, err := runGit(ctx, repoDir, "add", "README.md"); err != nil {
		t.Fatalf("git add seed: %v", err)
	}
	if _, err := runGit(
		ctx, repoDir,
		"-c", "commit.gpgsign=false",
		"-c", "user.name=Seed",
		"-c", "user.email=seed@example.com",
		"commit", "-q", "-m", "initial commit",
	); err != nil {
		t.Fatalf("git commit seed: %v", err)
	}

	fx := &cpFixture{
		st:             st,
		cas:            store.NewCASStore(dataDir),
		factoryID:      model.NewUUIDv7(),
		agentID:        model.NewUUIDv7(),
		blueprintRunID: model.NewUUIDv7(),
		stageRunID:     model.NewUUIDv7(),
		repoDir:        repoDir,
	}
	now := model.NowMS()
	if err := st.InWriteTx(ctx, func(wctx context.Context, tx *store.WriteTx) error {
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO factories (id, name, issue_prefix, created_at_ms, updated_at_ms)
			 VALUES (?, 'cp-factory', ?, ?, ?)`,
			fx.factoryID, "CP-"+fx.factoryID[:8], now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO agents (id, factory_id, name, created_at_ms, updated_at_ms)
			 VALUES (?, ?, 'coder', ?, ?)`,
			fx.agentID, fx.factoryID, now, now,
		); err != nil {
			return err
		}
		if _, err := tx.ExecContext(
			wctx,
			`INSERT INTO blueprint_runs (
			     id, factory_id, blueprint_name, blueprint_version, status, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, 'demo', '1.0.0', 'running', ?, ?)`,
			fx.blueprintRunID, fx.factoryID, now, now,
		); err != nil {
			return err
		}
		_, err := tx.ExecContext(
			wctx,
			`INSERT INTO stage_runs (
			     id, factory_id, blueprint_run_id, stage_key, agent_id, status, created_at_ms, updated_at_ms
			 ) VALUES (?, ?, ?, 'implement', ?, 'running', ?, ?)`,
			fx.stageRunID, fx.factoryID, fx.blueprintRunID, fx.agentID, now, now,
		)
		return err
	}); err != nil {
		t.Fatalf("seed checkpoint fixture: %v", err)
	}
	return fx
}

func TestGitCheckpointTrailersExcludeAndIdempotentReuse(t *testing.T) {
	fx := newCheckpointFixture(t)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(fx.repoDir, "main.go"), []byte("package main\n"), 0o600); err != nil {
		t.Fatalf("write main.go: %v", err)
	}
	excluded := []string{
		filepath.Join("node_modules", "pkg", "index.js"),
		filepath.Join("sub", "node_modules", "nested.js"),
		filepath.Join("target", "debug", "app.bin"),
		filepath.Join(".venv", "bin", "python"),
		filepath.Join("dist", "bundle.js"),
	}
	for _, rel := range excluded {
		full := filepath.Join(fx.repoDir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte("ignored\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	res1, err := RecordStageCheckpoint(ctx, fx.st, GitCheckpointRequest{
		BlueprintRunID:  fx.blueprintRunID,
		StageRunID:      fx.stageRunID,
		StageKey:        "implement",
		AttemptNum:      1,
		NextStageKey:    "handoff",
		Outcome:         "succeeded",
		WorkspaceDir:    fx.repoDir,
		EnsureRunBranch: true,
		GitEnabled:      true,
		OutputJSON:      []byte(`{"ok":true}`),
		ContextJSON:     []byte(`{"stage":"implement"}`),
	})
	if err != nil {
		t.Fatalf("first checkpoint failed: %v", err)
	}
	if res1.CommitSHA == "" || res1.Reused || res1.DiffBlobSHA256 == "" {
		t.Fatalf("unexpected first checkpoint result: %+v", res1)
	}

	branch, err := runGit(ctx, fx.repoDir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil || strings.TrimSpace(branch) != RunBranchName(fx.blueprintRunID) {
		t.Fatalf("expected branch %s, got %q err=%v", RunBranchName(fx.blueprintRunID), branch, err)
	}

	filesOut, err := runGit(ctx, fx.repoDir, "ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		t.Fatalf("git ls-tree: %v", err)
	}
	if !strings.Contains(filesOut, "main.go") {
		t.Fatalf("expected main.go committed, got %q", filesOut)
	}
	for _, banned := range []string{"node_modules/", "target/", ".venv/", "dist/"} {
		if strings.Contains(filesOut, banned) {
			t.Fatalf("excluded build artifact %s leaked into commit:\n%s", banned, filesOut)
		}
	}

	msg, err := runGit(ctx, fx.repoDir, "log", "-1", "--format=%B", "HEAD")
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	for _, trailer := range []string{
		TrailerFactoryRun + ": " + fx.blueprintRunID,
		TrailerFactoryStageRun + ": " + fx.stageRunID,
		TrailerFactoryAttempt + ": 1",
	} {
		if !strings.Contains(msg, trailer) {
			t.Fatalf("missing trailer %q in commit message:\n%s", trailer, msg)
		}
	}

	res2, err := RecordStageCheckpoint(ctx, fx.st, GitCheckpointRequest{
		BlueprintRunID:  fx.blueprintRunID,
		StageRunID:      fx.stageRunID,
		StageKey:        "implement",
		AttemptNum:      1,
		NextStageKey:    "handoff",
		Outcome:         "succeeded",
		WorkspaceDir:    fx.repoDir,
		EnsureRunBranch: true,
		GitEnabled:      true,
	})
	if err != nil {
		t.Fatalf("second idempotent checkpoint failed: %v", err)
	}
	if !res2.Reused || !res2.FromEffectLedger || res2.CommitSHA != res1.CommitSHA {
		t.Fatalf("expected effect_ledger idempotent reuse, got %+v", res2)
	}

	shaReuse, reused, err := localGitCheckpointCommit(
		ctx,
		GitCheckpointRequest{
			BlueprintRunID:  fx.blueprintRunID,
			StageRunID:      fx.stageRunID,
			AttemptNum:      1,
			WorkspaceDir:    fx.repoDir,
			EnsureRunBranch: true,
		},
		"retry",
		map[string]string{
			TrailerFactoryRun:      fx.blueprintRunID,
			TrailerFactoryStageRun: fx.stageRunID,
			TrailerFactoryAttempt:  "1",
		},
		DefaultExcludeGlobs,
	)
	if err != nil || !reused || shaReuse != res1.CommitSHA {
		t.Fatalf("expected clean HEAD trailer reuse with excluded artifacts present, got sha=%s reused=%v err=%v", shaReuse, reused, err)
	}
}

func TestCheckpointLargePayloadCASOffloadAndEffectLedger(t *testing.T) {
	fx := newCheckpointFixture(t)
	ctx := context.Background()

	bigPayload, err := json.Marshal(map[string]string{
		"blob": strings.Repeat("x", store.CASThresholdBytes+4096),
	})
	if err != nil {
		t.Fatalf("marshal big payload: %v", err)
	}

	res, err := RecordStageCheckpoint(ctx, fx.st, GitCheckpointRequest{
		BlueprintRunID: fx.blueprintRunID,
		StageRunID:     fx.stageRunID,
		StageKey:       "implement",
		AttemptNum:     2,
		Outcome:        "succeeded",
		OutputJSON:     bigPayload,
		ContextJSON:    bigPayload,
		GitEnabled:     false,
		CAS:            fx.cas,
	})
	if err != nil {
		t.Fatalf("checkpoint with large payload failed: %v", err)
	}
	if !res.OutputExternal || !res.ContextExternal {
		t.Fatalf("expected >64KiB output and context offloaded to CAS, got %+v", res)
	}

	var storedOut string
	if err := fx.st.InReadTx(ctx, func(rctx context.Context, tx *store.ReadTx) error {
		return tx.QueryRowContext(
			rctx, `SELECT json(output_jsonb) FROM stage_checkpoints WHERE id = ?`, res.CheckpointID,
		).Scan(&storedOut)
	}); err != nil {
		t.Fatalf("read stage_checkpoints: %v", err)
	}
	var ref struct {
		Digest string `json:"$cas_sha256"`
		Bytes  int    `json:"bytes"`
	}
	if err := json.Unmarshal([]byte(storedOut), &ref); err != nil || ref.Digest == "" || ref.Bytes != len(bigPayload) {
		t.Fatalf("expected CAS ref in output_jsonb, got %s", storedOut)
	}
	restored, err := fx.cas.Get(ref.Digest)
	if err != nil || !bytes.Equal(restored, bigPayload) {
		t.Fatalf("cas restore mismatch: err=%v len=%d", err, len(restored))
	}

	opKey := OperationKey{
		BlueprintRunID: fx.blueprintRunID,
		StageRunID:     fx.stageRunID,
		AttemptNum:     3,
		EffectKind:     EffectSafeOutputPR,
	}
	rec, exists, err := CheckOrRecord(ctx, fx.st, opKey, 1000)
	if err != nil || exists || rec.Status != EffectPending {
		t.Fatalf("first CheckOrRecord: rec=%+v exists=%v err=%v", rec, exists, err)
	}
	if err := MarkFailed(ctx, fx.st, opKey, "transient network", 1010); err != nil {
		t.Fatalf("MarkFailed: %v", err)
	}
	recRetry, existsRetry, err := CheckOrRecord(ctx, fx.st, opKey, 1020)
	if err != nil || existsRetry || recRetry.Status != EffectPending {
		t.Fatalf("expected failed effect retryable: rec=%+v exists=%v err=%v", recRetry, existsRetry, err)
	}
	if err := MarkCommitted(ctx, fx.st, opKey, json.RawMessage(`{"pr":42}`), 1030); err != nil {
		t.Fatalf("MarkCommitted: %v", err)
	}
	recDup, existsDup, err := CheckOrRecord(ctx, fx.st, opKey, 1040)
	if err != nil || !existsDup || recDup.Status != EffectCommitted {
		t.Fatalf("expected committed effect dedup: rec=%+v exists=%v err=%v", recDup, existsDup, err)
	}
	looked, found, err := Lookup(ctx, fx.st, opKey)
	if err != nil || !found || looked.Status != EffectCommitted {
		t.Fatalf("Lookup committed effect: rec=%+v found=%v err=%v", looked, found, err)
	}
}

type stubGitBridge struct {
	called bool
}

func (s *stubGitBridge) CheckpointCommit(
	_ context.Context,
	_, _ string,
	_ map[string]string,
	_ []string,
) (string, bool, error) {
	s.called = true
	return "0123456789abcdef0123456789abcdef01234567", false, nil
}

func (s *stubGitBridge) GitDiff(_ context.Context, _, _ string, _ int) (string, error) {
	return "diff --git a/x b/x\n+hello\n", nil
}

func TestCheckpointDelegatesToGitBridge(t *testing.T) {
	fx := newCheckpointFixture(t)
	bridge := &stubGitBridge{}
	res, err := RecordStageCheckpoint(context.Background(), fx.st, GitCheckpointRequest{
		BlueprintRunID: fx.blueprintRunID,
		StageRunID:     fx.stageRunID,
		StageKey:       "implement",
		AttemptNum:     4,
		Outcome:        "succeeded",
		WorkspaceDir:   fx.repoDir,
		GitEnabled:     true,
		Bridge:         bridge,
		CAS:            fx.cas,
	})
	if err != nil {
		t.Fatalf("bridge checkpoint failed: %v", err)
	}
	if !bridge.called || res.CommitSHA != "0123456789abcdef0123456789abcdef01234567" || res.DiffBlobSHA256 == "" {
		t.Fatalf("unexpected bridge checkpoint result: %+v called=%v", res, bridge.called)
	}
}
