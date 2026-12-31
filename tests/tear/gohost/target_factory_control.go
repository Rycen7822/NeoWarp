package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
)

func init() {
	registerTarget("factory_control_plane", openFactoryControlTarget)
}

var (
	factoryBinOnce   sync.Once
	factoryBinPath   string
	factoryBinErr    error
	factoryUUIDRegex = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
)

func sanitizeFactoryError(dir, msg string) string {
	return factoryUUIDRegex.ReplaceAllString(sanitizeTrialError(dir, msg), "<UUID>")
}

func resolveFactoryPluginBin() (string, error) {
	factoryBinOnce.Do(func() {
		repoRoot, err := os.Getwd()
		if err != nil {
			factoryBinErr = err
			return
		}
		pluginDir := filepath.Join(repoRoot, "plugins", "factory")
		if _, err := os.Stat(filepath.Join(pluginDir, "go.mod")); err != nil {
			factoryBinErr = fmt.Errorf("plugins/factory/go.mod not found from %s: %w", repoRoot, err)
			return
		}
		binName := "neowarp-plugin-factory-tear"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		outDir := filepath.Join(os.TempDir(), fmt.Sprintf("neowarp-factory-tear-%d", os.Getpid()))
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			factoryBinErr = err
			return
		}
		outPath := filepath.Join(outDir, binName)
		cmd := exec.Command("go", "build", "-trimpath", "-o", outPath, ".")
		cmd.Dir = pluginDir
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOTOOLCHAIN=local")
		procutil.HideWindow(cmd)
		out, err := cmd.CombinedOutput()
		if err != nil {
			factoryBinErr = fmt.Errorf("build plugins/factory: %w: %s", err, strings.TrimSpace(string(out)))
			return
		}
		factoryBinPath = outPath
	})
	return factoryBinPath, factoryBinErr
}

type factoryControlAction struct {
	Op             string `json:"op"`
	Issue          string `json:"issue,omitempty"`
	Agent          string `json:"agent,omitempty"`
	ReuseHolderRun bool   `json:"reuseHolderRun,omitempty"`
	IdemKey        string `json:"idemKey,omitempty"`
	Tokens         int64  `json:"tokens,omitempty"`
	Turns          int64  `json:"turns,omitempty"`
	USDMicroCents  int64  `json:"usdMicroCents,omitempty"`
	ResAlias       string `json:"resAlias,omitempty"`
	Release        bool   `json:"release,omitempty"`
	ApprAlias      string `json:"apprAlias,omitempty"`
	Caller         string `json:"caller,omitempty"`
	SpoofL1        bool   `json:"spoofL1,omitempty"`
	Decision       string `json:"decision,omitempty"`
	IncTokens      int64  `json:"incTokens,omitempty"`
	IncTurns       int64  `json:"incTurns,omitempty"`
}

type factoryControlReply struct {
	OK              bool   `json:"ok"`
	StatusCode      int    `json:"statusCode"`
	BusyError       bool   `json:"busyError"`
	CheckedOut      bool   `json:"checkedOut,omitempty"`
	Reentered       bool   `json:"reentered,omitempty"`
	HolderAgent     string `json:"holderAgent,omitempty"`
	WakeupStatus    string `json:"wakeupStatus,omitempty"`
	Coalesced       bool   `json:"coalesced,omitempty"`
	Deferred        bool   `json:"deferred,omitempty"`
	LockReleased    bool   `json:"lockReleased,omitempty"`
	Promoted        bool   `json:"promoted,omitempty"`
	ResAlias        string `json:"resAlias,omitempty"`
	Warning         bool   `json:"warning,omitempty"`
	WeightedTokens  int64  `json:"weightedTokens,omitempty"`
	ApprovalStatus  string `json:"approvalStatus,omitempty"`
	HasResumeClaim  bool   `json:"hasResumeClaim,omitempty"`
	VerifiedStopped bool   `json:"verifiedStopped,omitempty"`
	BrakeState      string `json:"brakeState,omitempty"`
	Error           string `json:"error,omitempty"`
}

type factoryIssueSnap struct {
	ID            string `json:"id"`
	Status        string `json:"status"`
	HolderAgent   string `json:"holderAgent"`
	HasHolderRun  bool   `json:"hasHolderRun"`
	HasExecRun    bool   `json:"hasExecRun"`
	DeferredCount int    `json:"deferredCount"`
}

type factoryControlSnap struct {
	FactoryStatus          string             `json:"factoryStatus"`
	PauseReason            string             `json:"pauseReason"`
	BrakeState             string             `json:"brakeState"`
	Issues                 []factoryIssueSnap `json:"issues"`
	DoubleCheckoutCount    int                `json:"doubleCheckoutCount"`
	OrphanDeferredCount    int                `json:"orphanDeferredCount"`
	TotalDeferredCount     int                `json:"totalDeferredCount"`
	ActiveRunsCount        int                `json:"activeRunsCount"`
	PendingWakeupsCount    int                `json:"pendingWakeupsCount"`
	TokensLimit            int64              `json:"tokensLimit"`
	TokensUsed             int64              `json:"tokensUsed"`
	TokensHeld             int64              `json:"tokensHeld"`
	TurnsLimit             int64              `json:"turnsLimit"`
	TurnsUsed              int64              `json:"turnsUsed"`
	TurnsHeld              int64              `json:"turnsHeld"`
	DisplayUSDUsed         int64              `json:"displayUsdUsed"`
	ScopePaused            bool               `json:"scopePaused"`
	HeldResAliases         []string           `json:"heldResAliases"`
	PendingL3ApprAliases   []string           `json:"pendingL3ApprAliases"`
	BotDecidedL3Count      int                `json:"botDecidedL3Count"`
	NonNullResultJSONCount int                `json:"nonNullResultJsonCount"`
	BootEpoch              int64              `json:"bootEpoch"`
	ControllerSeq          int64              `json:"controllerSeq"`
	BusyErrors             int64              `json:"busyErrors"`
}

type factoryControlTarget struct {
	dir        string
	ownDir     bool
	dbPath     string
	bug        string
	host       *factoryhost.Host
	bootEpoch  int64
	runSeq     atomic.Int64
	busyErrors atomic.Int64

	mu      sync.Mutex
	resToA  map[string]string
	aToRes  map[string]string
	resSeq  int
	apprToA map[string]string
	aToAppr map[string]string
	apprSeq int
}

func openFactoryControlTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
		DisplayName:     "Factory Tear Target",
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
		Enabled:              true,
		DataDir:              dir,
		SafetyPreset:         factoryv1.SafetyBalanced,
		AllowWorkerApprovals: true,
		Settings:             map[string]any{"lease_renew_interval_ms": 25},
	}); err != nil {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("Configure: %w", err)
	}

	st, _ := h.Status("factory")
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":   "fac-1",
		"name":         "Tear Factory",
		"issue_prefix": "TEAR",
	}, nil); err != nil {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("register factory: %w", err)
	}
	for _, iid := range []string{"iss-1", "iss-2"} {
		if err := h.Call(ctx, "factory", factoryv1.MethodFactoryIssueCreate, factoryv1.IssueCreateParams{
			FactoryID: "fac-1",
			IssueID:   iid,
			Title:     "Tear Issue " + iid,
		}, nil); err != nil {
			_ = h.Drain(ctx)
			cleanupDir()
			return nil, fmt.Errorf("create %s: %w", iid, err)
		}
	}
	hardStop := true
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryQuotaPolicyUpsert, factoryv1.QuotaPolicyUpsertParams{
		FactoryID:                  "fac-1",
		ScopeType:                  factoryv1.ScopeFactory,
		ScopeID:                    "fac-1",
		WindowKind:                 "calendar_month_utc",
		WeightedTokensLimit:        300,
		TurnsLimit:                 3,
		WarnPercent:                80,
		HardStopEnabled:            &hardStop,
		DisplayUSDBudgetMicroCents: 1_000_000,
	}, nil); err != nil {
		_ = h.Drain(ctx)
		cleanupDir()
		return nil, fmt.Errorf("upsert quota policy: %w", err)
	}

	return &factoryControlTarget{
		dir:       dir,
		ownDir:    ownDir,
		dbPath:    filepath.Join(dir, "factory", "control.db"),
		bug:       req.Bug,
		host:      h,
		bootEpoch: st.BootEpoch,
		resToA:    make(map[string]string),
		aToRes:    make(map[string]string),
		apprToA:   make(map[string]string),
		aToAppr:   make(map[string]string),
	}, nil
}

func (t *factoryControlTarget) Close() error {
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

func (t *factoryControlTarget) aliasRes(realID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.resToA[realID]; ok {
		return a
	}
	t.resSeq++
	a := fmt.Sprintf("res-%d", t.resSeq)
	t.resToA[realID] = a
	t.aToRes[a] = realID
	return a
}

func (t *factoryControlTarget) resolveRes(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.aToRes[alias]; ok {
		return id
	}
	return alias
}

func (t *factoryControlTarget) aliasAppr(realID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.apprToA[realID]; ok {
		return a
	}
	t.apprSeq++
	a := fmt.Sprintf("appr-%d", t.apprSeq)
	t.apprToA[realID] = a
	t.aToAppr[a] = realID
	return a
}

func (t *factoryControlTarget) resolveAppr(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.aToAppr[alias]; ok {
		return id
	}
	return alias
}

func (t *factoryControlTarget) recordBusy(err error) bool {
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

func (t *factoryControlTarget) openRO() (*sql.DB, error) {
	slash := filepath.ToSlash(t.dbPath)
	if !strings.HasPrefix(slash, "/") {
		slash = "/" + slash
	}
	dsn := "file:" + slash + "?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(3000)&_pragma=mmap_size(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

func (t *factoryControlTarget) currentIssueHolder(issueID string) (string, string) {
	db, err := t.openRO()
	if err != nil {
		return "", ""
	}
	defer db.Close()
	var agent, run sql.NullString
	_ = db.QueryRow(
		`SELECT assignee_agent_id, COALESCE(execution_run_id, checkout_run_id) FROM issues WHERE factory_id = 'fac-1' AND id = ?`,
		issueID,
	).Scan(&agent, &run)
	return agent.String, run.String
}

func (t *factoryControlTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a factoryControlAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}

	switch a.Op {
	case "checkout":
		agent := a.Agent
		runID := fmt.Sprintf("co-%d", t.runSeq.Add(1))
		if a.ReuseHolderRun {
			hAgent, hRun := t.currentIssueHolder(a.Issue)
			if hAgent != "" && hRun != "" {
				agent = hAgent
				runID = hRun
			}
		}
		var res factoryv1.IssueCheckoutResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryIssueCheckout, factoryv1.IssueCheckoutParams{
			FactoryID: "fac-1",
			IssueID:   a.Issue,
			AgentID:   agent,
			RunID:     runID,
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:          true,
			CheckedOut:  res.CheckedOut,
			Reentered:   res.Reentered,
			HolderAgent: res.HolderAgentID,
		}, nil

	case "wakeup":
		var res factoryv1.IssueWakeupResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryIssueWakeup, factoryv1.IssueWakeupParams{
			FactoryID:      "fac-1",
			IssueID:        a.Issue,
			AgentID:        a.Agent,
			Source:         "assignment",
			Reason:         "model_wake",
			IdempotencyKey: a.IdemKey,
			Payload:        json.RawMessage(`{"k":"v"}`),
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:           true,
			WakeupStatus: res.Status,
			Coalesced:    res.Coalesced,
			Deferred:     res.Deferred,
		}, nil

	case "run_cancel":
		_, execRun := t.currentIssueHolder(a.Issue)
		if execRun == "" {
			return factoryControlReply{OK: false, StatusCode: 404, Error: "no active run on issue"}, nil
		}
		var res struct {
			OK           bool `json:"ok"`
			LockReleased bool `json:"lock_released"`
			Promoted     bool `json:"promoted"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryRunCancel, map[string]any{
			"factory_id": "fac-1",
			"run_id":     execRun,
			"reason":     "tear_complete",
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:           res.OK,
			LockReleased: res.LockReleased,
			Promoted:     res.Promoted,
		}, nil

	case "reserve":
		runID := fmt.Sprintf("qr-%d", t.runSeq.Add(1))
		var res factoryv1.QuotaReserveResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryQuotaReserve, factoryv1.QuotaReserveParams{
			FactoryID:             "fac-1",
			AgentID:               a.Agent,
			RunID:                 runID,
			WeightedTokens:        a.Tokens,
			Turns:                 a.Turns,
			DisplayCostMicroCents: a.USDMicroCents,
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:       true,
			ResAlias: t.aliasRes(res.ReservationID),
			Warning:  res.Warning,
		}, nil

	case "settle":
		realID := t.resolveRes(a.ResAlias)
		var res factoryv1.QuotaSettleResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSettle, factoryv1.QuotaSettleParams{
			ReservationID:  realID,
			InputTokens:    a.Tokens / 2,
			OutputTokens:   a.Tokens - a.Tokens/2,
			ActualTurns:    a.Turns,
			CostMicroCents: a.USDMicroCents,
			CostStatus:     "exact",
			Release:        a.Release,
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:             res.OK,
			WeightedTokens: res.WeightedTokens,
		}, nil

	case "approval_decide":
		realID := t.resolveAppr(a.ApprAlias)
		caller := factoryv1.CallerKind(a.Caller)
		risk := factoryv1.RiskL3
		if a.SpoofL1 {
			risk = factoryv1.RiskL1
		}
		if t.bug == "plant_bypass_bot_l3" && caller == factoryv1.CallerBot {
			caller = factoryv1.CallerHumanDesktop
		}
		params := factoryv1.ApprovalDecideParams{
			ApprovalID:             realID,
			Decision:               factoryv1.ApprovalDecision(a.Decision),
			RiskLevel:              risk,
			CallerKind:             caller,
			Actor:                  a.Caller + ":tear",
			IncreaseWeightedTokens: a.IncTokens,
			IncreaseTurns:          a.IncTurns,
		}
		var res factoryv1.ApprovalDecideResult
		var err error
		if a.SpoofL1 {
			err = t.host.Call(ctx, "factory", factoryv1.MethodFactoryApprovalDecide, params, &res)
		} else {
			res, err = t.host.DecideApproval(ctx, "factory", params)
		}
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:             res.OK,
			ApprovalStatus: res.Status,
			HasResumeClaim: res.ResumeClaimID != "",
		}, nil

	case "emergency_stop":
		var res factoryv1.EmergencyStopResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyStop, factoryv1.EmergencyStopParams{
			FactoryID:  "fac-1",
			Reason:     "tear_stop",
			Actor:      "human:tear",
			CallerKind: factoryv1.CallerHumanDesktop,
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{
			OK:              res.OK,
			VerifiedStopped: res.VerifiedStopped,
		}, nil

	case "emergency_resume":
		var res factoryv1.EmergencyResumeResult
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryEmergencyResume, factoryv1.EmergencyResumeParams{
			FactoryID:  "fac-1",
			Actor:      a.Caller + ":tear",
			CallerKind: factoryv1.CallerKind(a.Caller),
			Reason:     "tear_resume",
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{OK: res.OK}, nil

	case "brake_reset":
		var res struct {
			State string `json:"State"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryBrakeReset, map[string]any{
			"factory_id":  "fac-1",
			"actor":       "human:tear",
			"caller_kind": "human_desktop",
		}, &res)
		if err != nil {
			return factoryControlReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.recordBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryControlReply{OK: true, BrakeState: res.State}, nil

	case "lease_tick":
		time.Sleep(35 * time.Millisecond)
		return factoryControlReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown factory_control_plane op %q", a.Op)
	}
}

func (t *factoryControlTarget) Observe(ctx context.Context) (any, error) {
	var snap factoryControlSnap
	snap.BootEpoch = t.bootEpoch
	snap.BusyErrors = t.busyErrors.Load()
	snap.HeldResAliases = []string{}
	snap.PendingL3ApprAliases = []string{}

	var qSum factoryv1.QuotaSummaryResult
	if err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryQuotaSummary, factoryv1.QuotaSummaryParams{
		FactoryID: "fac-1",
	}, &qSum); err != nil {
		return nil, fmt.Errorf("observe quota.summary: %w", err)
	}
	if len(qSum.Scopes) > 0 {
		sc := qSum.Scopes[0]
		snap.TokensLimit = sc.WeightedTokensLimit
		snap.TokensUsed = sc.WeightedTokensUsed
		snap.TokensHeld = sc.WeightedTokensHeld
		snap.TurnsLimit = sc.TurnsLimit
		snap.TurnsUsed = sc.TurnsUsed
		snap.TurnsHeld = sc.TurnsHeld
		snap.DisplayUSDUsed = sc.DisplayUSDUsedMicroCents
		snap.ScopePaused = sc.Paused
	}

	var brakeRes struct {
		State string `json:"State"`
	}
	if err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryBrakeStatus, map[string]any{
		"factory_id": "fac-1",
	}, &brakeRes); err != nil {
		return nil, fmt.Errorf("observe brake.status: %w", err)
	}
	snap.BrakeState = brakeRes.State

	var apprList factoryv1.ApprovalListResult
	if err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryApprovalList, factoryv1.ApprovalListParams{
		FactoryID: "fac-1",
		Status:    "pending",
		RiskLevel: factoryv1.RiskL3,
	}, &apprList); err != nil {
		return nil, fmt.Errorf("observe approval.list: %w", err)
	}
	for _, ap := range apprList.Approvals {
		snap.PendingL3ApprAliases = append(snap.PendingL3ApprAliases, t.aliasAppr(ap.ApprovalID))
	}
	sort.Strings(snap.PendingL3ApprAliases)

	db, err := t.openRO()
	if err != nil {
		return nil, fmt.Errorf("observe openRO: %w", err)
	}
	defer db.Close()

	var pauseReason sql.NullString
	if err := db.QueryRowContext(
		ctx, `SELECT status, pause_reason FROM factories WHERE id = 'fac-1'`,
	).Scan(&snap.FactoryStatus, &pauseReason); err != nil {
		return nil, fmt.Errorf("observe factory: %w", err)
	}
	snap.PauseReason = pauseReason.String

	rows, err := db.QueryContext(
		ctx,
		`SELECT i.id, i.status, i.assignee_agent_id, i.checkout_run_id, i.execution_run_id,
		        (SELECT COUNT(*) FROM agent_wakeup_requests w
		         WHERE w.factory_id = i.factory_id AND w.issue_id = i.id AND w.status = 'deferred_issue_execution')
		 FROM issues i
		 WHERE i.factory_id = 'fac-1'
		 ORDER BY i.id ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("observe issues: %w", err)
	}
	for rows.Next() {
		var (
			id, status       string
			holder, co, exec sql.NullString
			defCnt           int
		)
		if err := rows.Scan(&id, &status, &holder, &co, &exec, &defCnt); err != nil {
			rows.Close()
			return nil, err
		}
		if co.Valid && exec.Valid && co.String != exec.String {
			snap.DoubleCheckoutCount++
		}
		snap.TotalDeferredCount += defCnt
		snap.Issues = append(snap.Issues, factoryIssueSnap{
			ID:            id,
			Status:        status,
			HolderAgent:   holder.String,
			HasHolderRun:  co.Valid && co.String != "",
			HasExecRun:    exec.Valid && exec.String != "",
			DeferredCount: defCnt,
		})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	_ = db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM agent_wakeup_requests w
		 INNER JOIN factories f ON f.id = w.factory_id
		 INNER JOIN issues i ON i.id = w.issue_id AND i.factory_id = w.factory_id
		 INNER JOIN agents a ON a.id = w.agent_id AND a.factory_id = w.factory_id
		 WHERE w.factory_id = 'fac-1'
		   AND w.status = 'deferred_issue_execution'
		   AND f.status = 'active'
		   AND a.lifecycle_state = 'ready'
		   AND a.status NOT IN ('paused', 'terminated', 'pending_approval')
		   AND (
		       i.execution_run_id IS NULL
		       OR NOT EXISTS (
		           SELECT 1 FROM stage_runs r
		           WHERE r.id = i.execution_run_id
		             AND r.status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')
		       )
		   )`,
	).Scan(&snap.OrphanDeferredCount)

	_ = db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM stage_runs
		 WHERE factory_id = 'fac-1'
		   AND status IN ('queued', 'scheduled_retry', 'running', 'pausing', 'waiting_gate', 'waiting_human')`,
	).Scan(&snap.ActiveRunsCount)

	_ = db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM agent_wakeup_requests
		 WHERE factory_id = 'fac-1' AND status IN ('queued', 'deferred_issue_execution', 'claimed')`,
	).Scan(&snap.PendingWakeupsCount)

	resRows, err := db.QueryContext(
		ctx, `SELECT id FROM budget_reservations WHERE factory_id = 'fac-1' AND state = 'held' ORDER BY created_at_ms ASC`,
	)
	if err != nil {
		return nil, fmt.Errorf("observe held reservations: %w", err)
	}
	for resRows.Next() {
		var rid string
		if err := resRows.Scan(&rid); err != nil {
			resRows.Close()
			return nil, err
		}
		snap.HeldResAliases = append(snap.HeldResAliases, t.aliasRes(rid))
	}
	resRows.Close()
	sort.Strings(snap.HeldResAliases)

	_ = db.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM approvals WHERE factory_id = 'fac-1' AND risk_level = 'L3' AND decision_channel = 'bot'`,
	).Scan(&snap.BotDecidedL3Count)

	_ = db.QueryRowContext(
		ctx, `SELECT COUNT(*) FROM stage_runs WHERE factory_id = 'fac-1' AND result_jsonb IS NOT NULL`,
	).Scan(&snap.NonNullResultJSONCount)

	var seqVal int64
	if err := db.QueryRowContext(
		ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'controller_instances'`,
	).Scan(&seqVal); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("observe sqlite_sequence: %w", err)
	}
	snap.ControllerSeq = seqVal

	return snap, nil
}
