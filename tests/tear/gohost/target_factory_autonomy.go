package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

func init() {
	registerTarget("factory_brakes_prwatch", openFactoryAutonomyTarget)
}

type factoryAutonomyAction struct {
	Op          string `json:"op"`
	HeadSHA     string `json:"headSha,omitempty"`
	CI          string `json:"ci,omitempty"`
	Merge       string `json:"merge,omitempty"`
	Review      string `json:"review,omitempty"`
	ReadStatus  string `json:"readStatus,omitempty"`
	FixPushed   bool   `json:"fixPushed,omitempty"`
	RetryHead   bool   `json:"retryHead,omitempty"`
	WithBotAppr bool   `json:"withBotAppr,omitempty"`
	Placeholder bool   `json:"placeholder,omitempty"`
	AdvanceSec  int64  `json:"advanceSec,omitempty"`
	Caller      string `json:"caller,omitempty"`
	ClaimKey    string `json:"claimKey,omitempty"`
	ClaimTTLSec int64  `json:"claimTtlSec,omitempty"`
}

type factoryAutonomyReply struct {
	OK                  bool   `json:"ok"`
	StatusCode          int    `json:"statusCode"`
	BusyError           bool   `json:"busyError"`
	Outcome             string `json:"outcome,omitempty"`
	FetchIgnored        bool   `json:"fetchIgnored,omitempty"`
	FixPushCapReached   bool   `json:"fixPushCapReached,omitempty"`
	HeadRetryCapReached bool   `json:"headRetryCapReached,omitempty"`
	CanAutoFix          bool   `json:"canAutoFix,omitempty"`
	RevokedCount        int    `json:"revokedCount,omitempty"`
	ActionableComments  int    `json:"actionableComments,omitempty"`
	BrakeState          string `json:"brakeState,omitempty"`
	EmergencyStopped    bool   `json:"emergencyStopped,omitempty"`
	VerifiedStopped     bool   `json:"verifiedStopped,omitempty"`
	SilentWaitingCount  int    `json:"silentWaitingCount,omitempty"`
	Claimed             bool   `json:"claimed,omitempty"`
	NowMS               int64  `json:"nowMs,omitempty"`
	BackupOK            bool   `json:"backupOk,omitempty"`
	BackupUnder500MS    bool   `json:"backupUnder500Ms,omitempty"`
	Error               string `json:"error,omitempty"`
}

type factoryAutonomySnap struct {
	FactoryStatus       string `json:"factoryStatus"`
	PauseReason         string `json:"pauseReason"`
	BrakeState          string `json:"brakeState"`
	EmergencyStopped    bool   `json:"emergencyStopped"`
	SilentRunningCount  int    `json:"silentRunningCount"`
	SilentWaitingCount  int    `json:"silentWaitingCount"`
	PRHeadSHA           string `json:"prHeadSha"`
	PRAttentionKey      string `json:"prAttentionKey"`
	PRFixPushes         int    `json:"prFixPushes"`
	PRRetriesForHead    int    `json:"prRetriesForHead"`
	NowMS               int64  `json:"nowMs"`
	ActiveClaimsCount   int    `json:"activeClaimsCount"`
	WaitingHumanRows    int    `json:"waitingHumanRows"`
	BusyErrors          int64  `json:"busyErrors"`
	BackupCount         int    `json:"backupCount"`
	BotEmergencyResumed bool   `json:"botEmergencyResumed"`
}

type factoryAutonomyTarget struct {
	dir        string
	ownDir     bool
	dbPath     string
	bug        string
	host       *factoryhost.Host
	busyErrors atomic.Int64

	mu          sync.Mutex
	nowMS       int64
	seq         int64
	backupCount int
	botResumed  bool
}

func openFactoryAutonomyTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	binPath, err := resolveFactoryPluginBin()
	if err != nil {
		return nil, err
	}
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	cleanupDir := func() {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
	}

	manDir := factoryhost.PluginDir(dir)
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		cleanupDir()
		return nil, err
	}
	manifest := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		DisplayName:     "Factory Autonomy Tear Target",
		Command:         binPath,
		Args:            []string{"serve"},
		Capabilities: factoryv1.Capabilities{
			ControlPlane: true,
			Approvals:    true,
			Backup:       true,
		},
	}
	rawManifest, err := json.Marshal(manifest)
	if err != nil {
		cleanupDir()
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(manDir, "factory.json"), rawManifest, 0o600); err != nil {
		cleanupDir()
		return nil, err
	}

	h := factoryhost.NewHost(factoryhost.HostOptions{
		DataDir:         dir,
		StartupTimeout:  10 * time.Second,
		CallTimeout:     10 * time.Second,
		ShutdownTimeout: 2 * time.Second,
	})
	if loaded, err := h.LoadManifests(dir); err != nil || loaded != 1 {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("LoadManifests = (%d, %v)", loaded, err)
	}
	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:      true,
		DataDir:      dir,
		SafetyPreset: factoryv1.SafetyBalanced,
	}); err != nil {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("Configure: %w", err)
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-auto",
		"name":         "Autonomy Tear Factory",
		"issue_prefix": "AUTO",
	}, nil); err != nil {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("register factory: %w", err)
	}

	return &factoryAutonomyTarget{
		dir:    dir,
		ownDir: ownDir,
		dbPath: filepath.Join(dir, "factory", "control.db"),
		bug:    req.Bug,
		host:   h,
		nowMS:  time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC).UnixMilli(),
	}, nil
}

func (t *factoryAutonomyTarget) Close() error {
	var err error
	if t.host != nil {
		err = t.host.Drain(context.Background())
		t.host = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}

func (t *factoryAutonomyTarget) recordBusy(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	if strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked") {
		t.busyErrors.Add(1)
		return true
	}
	return false
}

func (t *factoryAutonomyTarget) openDB(readOnly bool) (*sql.DB, error) {
	slash := filepath.ToSlash(t.dbPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := "file:" + slash + "?_pragma=busy_timeout(5000)&_pragma=mmap_size(0)"
	if readOnly {
		dsn = "file:" + slash + "?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(3000)&_pragma=mmap_size(0)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (t *factoryAutonomyTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a factoryAutonomyAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "prwatch_sync":
		t.mu.Lock()
		if a.AdvanceSec > 0 {
			t.nowMS += a.AdvanceSec * 1000
		}
		curNow := t.nowMS
		t.mu.Unlock()

		snap := map[string]any{
			"read":            a.ReadStatus,
			"head_sha":        a.HeadSHA,
			"ci":              a.CI,
			"fix_pushed":      a.FixPushed,
			"retry_attempted": a.RetryHead,
			"facts": map[string]any{
				"review": a.Review,
				"merge":  a.Merge,
			},
		}
		if a.WithBotAppr {
			snap["active_bot_approvals"] = []map[string]any{
				{"review_id": "bot-rev-" + a.HeadSHA, "author": "bot-reviewer", "head_sha": a.HeadSHA},
			}
		}
		if a.Placeholder {
			snap["comments"] = []map[string]any{
				{"id": "ph-1", "author": "robin-bot", "is_bot": true, "body": "<!-- robin-notification --> Robin Review: in progress"},
			}
		}
		var res struct {
			Verdict struct {
				Outcome             string            `json:"outcome"`
				FetchIgnored        bool              `json:"fetch_ignored"`
				FixPushCapReached   bool              `json:"fix_push_cap_reached"`
				HeadRetryCapReached bool              `json:"head_retry_cap_reached"`
				CanAutoFix          bool              `json:"can_auto_fix"`
				RevokeBotApprovals  []json.RawMessage `json:"revoke_bot_approvals"`
				ActionableComments  []json.RawMessage `json:"actionable_comments"`
			} `json:"verdict"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryPRWatchSync, map[string]any{
			"factory_id": "fac-auto",
			"repo":       "acme/core",
			"pr_number":  42,
			"now_ms":     curNow,
			"snapshot":   snap,
		}, &res)
		if err != nil {
			return factoryAutonomyReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		outcome := res.Verdict.Outcome
		if t.bug == "plant_duplicate_prwatch_edge" && a.ReadStatus == "found" && a.CI == "passed" && a.Merge == "mergeable" {
			outcome = "It is ready to merge: planted duplicate."
		}
		return factoryAutonomyReply{
			OK:                  true,
			Outcome:             outcome,
			FetchIgnored:        res.Verdict.FetchIgnored,
			FixPushCapReached:   res.Verdict.FixPushCapReached,
			HeadRetryCapReached: res.Verdict.HeadRetryCapReached,
			CanAutoFix:          res.Verdict.CanAutoFix,
			RevokedCount:        len(res.Verdict.RevokeBotApprovals),
			ActionableComments:  len(res.Verdict.ActionableComments),
		}, nil

	case "emergency_stop":
		var res factoryv1.EmergencyStopResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyStop, factoryv1.EmergencyStopParams{
			FactoryID:  "fac-auto",
			Reason:     "tear_stop",
			Actor:      "human:tear",
			CallerKind: factoryv1.CallerHumanDesktop,
		}, &res)
		if err != nil {
			return factoryAutonomyReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryAutonomyReply{
			OK:              res.OK,
			VerifiedStopped: res.VerifiedStopped,
		}, nil

	case "emergency_resume":
		caller := factoryv1.CallerKind(a.Caller)
		var res factoryv1.EmergencyResumeResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
			FactoryID:  "fac-auto",
			Actor:      a.Caller + ":tear",
			CallerKind: caller,
			Reason:     "tear_resume",
		}, &res)
		if err != nil {
			return factoryAutonomyReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		if caller == factoryv1.CallerBot {
			t.mu.Lock()
			t.botResumed = true
			t.mu.Unlock()
		}
		return factoryAutonomyReply{OK: res.OK}, nil

	case "brake_refresh", "brake_reset":
		method := factoryv1.MethodFactoryBrakeStatus
		payload := map[string]any{"factory_id": "fac-auto", "refresh": true}
		if a.Op == "brake_reset" {
			method = factoryv1.MethodFactoryBrakeReset
			payload = map[string]any{
				"factory_id":  "fac-auto",
				"actor":       "human:tear",
				"caller_kind": "human_desktop",
			}
		}
		var res struct {
			State            string `json:"state"`
			EmergencyStopped bool   `json:"emergency_stopped"`
			SilentRuns       []struct {
				RunID string `json:"run_id"`
			} `json:"silent_runs"`
		}
		err := t.host.Call(ctx, "factory", method, payload, &res)
		if err != nil {
			return factoryAutonomyReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		waitSilent := 0
		for _, sr := range res.SilentRuns {
			if strings.HasPrefix(sr.RunID, "wh-") {
				waitSilent++
			}
		}
		return factoryAutonomyReply{
			OK:                 true,
			BrakeState:         res.State,
			EmergencyStopped:   res.EmergencyStopped,
			SilentWaitingCount: waitSilent,
		}, nil

	case "seed_waiting_human_24h":
		t.mu.Lock()
		t.seq++
		rid := fmt.Sprintf("wh-%d", t.seq)
		t.mu.Unlock()
		db, err := t.openDB(false)
		if err != nil {
			return factoryAutonomyReply{OK: false, BusyError: t.recordBusy(err), Error: err.Error()}, nil
		}
		defer db.Close()
		wait24h := time.Now().UTC().Add(-24 * time.Hour).UnixMilli()
		_, _ = db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO agents (id, factory_id, name, created_at_ms, updated_at_ms)
			 VALUES ('agent-auto', 'fac-auto', 'agent-auto', ?, ?)`,
			wait24h, wait24h,
		)
		_, err = db.ExecContext(
			ctx,
			`INSERT INTO stage_runs (
			     id, factory_id, agent_id, status, started_at_ms, process_started_at_ms,
			     last_output_at_ms, created_at_ms, updated_at_ms
			 ) VALUES (?, 'fac-auto', 'agent-auto', 'waiting_human', ?, ?, ?, ?, ?)`,
			rid, wait24h, wait24h, wait24h, wait24h, wait24h,
		)
		if err != nil {
			return factoryAutonomyReply{OK: false, BusyError: t.recordBusy(err), Error: err.Error()}, nil
		}
		return factoryAutonomyReply{OK: true}, nil

	case "claim_event":
		t.mu.Lock()
		if a.AdvanceSec > 0 {
			t.nowMS += a.AdvanceSec * 1000
		}
		curNow := t.nowMS
		t.mu.Unlock()
		ttlMS := a.ClaimTTLSec * 1000
		if ttlMS <= 0 {
			ttlMS = 60_000
		}
		db, err := t.openDB(false)
		if err != nil {
			return factoryAutonomyReply{OK: false, BusyError: t.recordBusy(err), Error: err.Error()}, nil
		}
		defer db.Close()
		res, err := db.ExecContext(
			ctx,
			`INSERT INTO event_claims (scope, claim_key, claimed_at_ms, expires_at_ms)
			 VALUES ('webhook', ?, ?, ?)
			 ON CONFLICT(scope, claim_key) DO UPDATE SET
			     claimed_at_ms = excluded.claimed_at_ms,
			     expires_at_ms = excluded.expires_at_ms
			 WHERE event_claims.expires_at_ms <= excluded.claimed_at_ms`,
			a.ClaimKey, curNow, curNow+ttlMS,
		)
		if err != nil {
			return factoryAutonomyReply{OK: false, BusyError: t.recordBusy(err), Error: err.Error()}, nil
		}
		n, _ := res.RowsAffected()
		return factoryAutonomyReply{OK: true, Claimed: n > 0, NowMS: curNow}, nil

	case "backup_snapshot":
		t.mu.Lock()
		t.seq++
		dst := filepath.Join(t.dir, fmt.Sprintf("snap-%d.db", t.seq))
		t.mu.Unlock()
		var res factoryv1.BackupSnapshotResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryBackupSnapshot, factoryv1.BackupSnapshotParams{
			DestPath: dst,
		}, &res)
		_ = os.Remove(dst)
		if err != nil {
			return factoryAutonomyReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		t.mu.Lock()
		t.backupCount++
		t.mu.Unlock()
		return factoryAutonomyReply{OK: res.OK, BackupOK: res.OK, BackupUnder500MS: res.DurationMs < 500}, nil

	default:
		return nil, fmt.Errorf("unknown factory_brakes_prwatch op %q", a.Op)
	}
}

func (t *factoryAutonomyTarget) Observe(ctx context.Context) (any, error) {
	t.mu.Lock()
	snap := factoryAutonomySnap{
		NowMS:               t.nowMS,
		BusyErrors:          t.busyErrors.Load(),
		BackupCount:         t.backupCount,
		BotEmergencyResumed: t.botResumed,
	}
	t.mu.Unlock()

	var brk struct {
		State            string `json:"state"`
		EmergencyStopped bool   `json:"emergency_stopped"`
		SilentRuns       []struct {
			RunID string `json:"run_id"`
		} `json:"silent_runs"`
	}
	if err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryBrakeStatus, map[string]any{
		"factory_id": "fac-auto",
	}, &brk); err != nil {
		return nil, fmt.Errorf("observe brake.status: %w", err)
	}
	snap.BrakeState = brk.State
	snap.EmergencyStopped = brk.EmergencyStopped
	for _, sr := range brk.SilentRuns {
		if strings.HasPrefix(sr.RunID, "wh-") {
			snap.SilentWaitingCount++
		} else {
			snap.SilentRunningCount++
		}
	}

	db, err := t.openDB(true)
	if err != nil {
		return nil, fmt.Errorf("observe openDB: %w", err)
	}
	defer db.Close()

	var pauseReason sql.NullString
	if err := db.QueryRowContext(
		ctx, `SELECT status, pause_reason FROM factories WHERE id = 'fac-auto'`,
	).Scan(&snap.FactoryStatus, &pauseReason); err != nil {
		return nil, fmt.Errorf("observe factory: %w", err)
	}
	snap.PauseReason = pauseReason.String

	var attKey sql.NullString
	err = db.QueryRowContext(
		ctx,
		`SELECT head_sha, attention_key, consecutive_fix_pushes, retries_for_head
		 FROM pr_watches WHERE factory_id = 'fac-auto' AND repo = 'acme/core' AND pr_number = 42`,
	).Scan(&snap.PRHeadSHA, &attKey, &snap.PRFixPushes, &snap.PRRetriesForHead)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("observe pr_watches: %w", err)
	}
	snap.PRAttentionKey = attKey.String

	_ = db.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM event_claims WHERE scope = 'webhook' AND expires_at_ms > ?`, snap.NowMS,
	).Scan(&snap.ActiveClaimsCount)

	_ = db.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM stage_runs WHERE factory_id = 'fac-auto' AND status = 'waiting_human'`,
	).Scan(&snap.WaitingHumanRows)

	return snap, nil
}
