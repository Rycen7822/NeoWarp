package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/catalog"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("factory_gates_parallel", openFactoryGatesTarget)
}

type factoryGatesAction struct {
	Op           string `json:"op"`
	RunAlias     string `json:"runAlias,omitempty"`
	ApprAlias    string `json:"apprAlias,omitempty"`
	Caller       string `json:"caller,omitempty"`
	Actor        string `json:"actor,omitempty"`
	Decision     string `json:"decision,omitempty"`
	SpoofL1      bool   `json:"spoofL1,omitempty"`
	FailBranchID string `json:"failBranchId,omitempty"`
}

type factoryGatesReply struct {
	OK               bool   `json:"ok"`
	StatusCode       int    `json:"statusCode"`
	BusyError        bool   `json:"busyError"`
	RunAlias         string `json:"runAlias,omitempty"`
	ApprAlias        string `json:"apprAlias,omitempty"`
	RunStatus        string `json:"runStatus,omitempty"`
	ApprovalStatus   string `json:"approvalStatus,omitempty"`
	ApprovedCount    int    `json:"approvedCount,omitempty"`
	PendingMoreVotes bool   `json:"pendingMoreVotes,omitempty"`
	RunResumed       bool   `json:"runResumed,omitempty"`
	Error            string `json:"error,omitempty"`
}

type factoryGatesRunSnap struct {
	Alias  string `json:"alias"`
	Status string `json:"status"`
}

type factoryGatesApprSnap struct {
	Alias     string `json:"alias"`
	RiskLevel string `json:"riskLevel"`
	Status    string `json:"status"`
	VoteCount int    `json:"voteCount"`
}

type factoryGatesSnap struct {
	Runs                              []factoryGatesRunSnap  `json:"runs"`
	PendingApprovals                  []factoryGatesApprSnap `json:"pendingApprovals"`
	WaitingHumanWithRunningStageCount int                    `json:"waitingHumanWithRunningStageCount"`
	OrphanPendingApprovalCount        int                    `json:"orphanPendingApprovalCount"`
	BotDecidedL3Count                 int                    `json:"botDecidedL3Count"`
	DoubleVoteApprovalCount           int                    `json:"doubleVoteApprovalCount"`
	CancelledRunWithFailedStageCount  int                    `json:"cancelledRunWithFailedStageCount"`
	DuplicateSucceededBranchCount     int                    `json:"duplicateSucceededBranchCount"`
	BusyErrors                        int64                  `json:"busyErrors"`
}

type tearGateAdapter struct {
	mu           sync.Mutex
	failBranch   string
	cancelActive bool
}

func (a *tearGateAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "tear-gate", Provider: "tear-gate", ProtocolTier: rpcv1.ProtocolTierOfficialRPC}
}

func (a *tearGateAdapter) ProbeModels(context.Context, catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{}, nil
}

func (a *tearGateAdapter) Open(_ context.Context, cfg adapters.SessionConfig) (adapters.LiveSession, error) {
	return &tearGateSession{adapter: a, id: cfg.SessionID, emit: cfg.OnEvent}, nil
}

type tearGateSession struct {
	adapter *tearGateAdapter
	id      string
	emit    func(adapters.SessionEvent)
}

func (s *tearGateSession) SessionID() string { return s.id }

func (s *tearGateSession) Send(_ context.Context, req adapters.PromptRequest) error {
	s.emit(adapters.SessionEvent{Kind: adapters.EventTurnStarted})
	s.adapter.mu.Lock()
	failTag := s.adapter.failBranch
	s.adapter.mu.Unlock()
	if failTag != "" && strings.Contains(req.Text, failTag) {
		s.emit(adapters.SessionEvent{Kind: adapters.EventError, Detail: "simulated branch crash"})
		return nil
	}
	s.emit(adapters.SessionEvent{Kind: adapters.EventTextDelta, Delta: `{"ok":true}`})
	s.emit(adapters.SessionEvent{Kind: adapters.EventTurnCompleted, StopReason: "end_turn"})
	return nil
}

func (s *tearGateSession) Interrupt(context.Context) error { return nil }

func (s *tearGateSession) SetModel(context.Context, string, string) error { return nil }

func (s *tearGateSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}

func (s *tearGateSession) Close(context.Context) error { return nil }

type factoryGatesTarget struct {
	dir        string
	ownDir     bool
	dbPath     string
	gateFacDir string
	parFacDir  string
	bug        string
	host       *factoryhost.Host
	caps       *factoryhost.CapabilitiesBridge
	adapter    *tearGateAdapter
	busyErrors atomic.Int64

	mu      sync.Mutex
	runToA  map[string]string
	aToRun  map[string]string
	runSeq  int
	apprToA map[string]string
	aToAppr map[string]string
	apprSeq int
	l1Seq   int
}

func writeTearRelFile(root, rel, content string) error {
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	return os.WriteFile(full, []byte(content), 0o600)
}

func openFactoryGatesTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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

	gateFacDir := filepath.Join(dir, "bp-gate")
	if err := writeTearRelFile(gateFacDir, "factory.yaml", `schemaVersion: "1.0.0"
name: tear-gate-bp
repositories:
  - owner: acme
    name: core
workerDefaults:
  model: gpt-5.4
blueprint:
  worker: foreman
  onFailure: exit
  start:
    to: build
  stages:
    build:
      kind: prompt
      worker: foreman
      workspaceIsolation: readonly_shared
      prompt: "TEAR_GATE_BUILD"
      gates:
        release_gate:
          mode: human
          prompt: "Approve release?"
          approvers:
            quorum: 2
            allowSelfApprove: false
      to:
        - stage: finish
          condition: "gate.release_gate.decision == 'approved'"
    finish:
      kind: prompt
      worker: foreman
      workspaceIsolation: readonly_shared
      prompt: "TEAR_GATE_FINISH"
      to: end
`); err != nil {
		cleanupDir()
		return nil, err
	}
	if err := writeTearRelFile(gateFacDir, "workers/foreman/worker.md", "---\nworkerRole: foreman\n---\nForeman.\n"); err != nil {
		cleanupDir()
		return nil, err
	}

	parFacDir := filepath.Join(dir, "bp-parallel")
	if err := writeTearRelFile(parFacDir, "factory.yaml", `schemaVersion: "1.0.0"
name: tear-par-bp
repositories:
  - owner: acme
    name: core
workerDefaults:
  model: gpt-5.4
blueprint:
  worker: foreman
  onFailure: exit
  start:
    to: fanout
  stages:
    fanout:
      kind: parallel
      worker: foreman
      workspaceIsolation: readonly_shared
      maxParallel: 3
      joinPolicy: wait_all
      x-readOnly: true
      prompt: "TEAR_PAR_ITEM: {{item}}"
      x-forEach: ["b-0", "b-1", "b-2"]
      to: end
`); err != nil {
		cleanupDir()
		return nil, err
	}
	if err := writeTearRelFile(parFacDir, "workers/foreman/worker.md", "---\nworkerRole: foreman\n---\nForeman.\n"); err != nil {
		cleanupDir()
		return nil, err
	}

	manDir := factoryhost.PluginDir(dir)
	if err := os.MkdirAll(manDir, 0o755); err != nil {
		cleanupDir()
		return nil, err
	}
	manifest := factoryv1.Manifest{
		ProtocolVersion: factoryv1.ProtocolVersion,
		ID:              "factory",
		DisplayName:     "Factory Gates Tear Target",
		Command:         binPath,
		Args:            []string{"serve"},
		Capabilities: factoryv1.Capabilities{
			Blueprints:   true,
			ControlPlane: true,
			Approvals:    true,
		},
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		cleanupDir()
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(manDir, "factory.json"), append(raw, '\n'), 0o600); err != nil {
		cleanupDir()
		return nil, err
	}

	ad := &tearGateAdapter{}
	backend := factoryhost.NewAdapterFactoryBackend(func(string) (adapters.Adapter, error) {
		return ad, nil
	})
	h := factoryhost.NewHost(factoryhost.HostOptions{
		DataDir:         dir,
		StartupTimeout:  15 * time.Second,
		CallTimeout:     15 * time.Second,
		ShutdownTimeout: 3 * time.Second,
		BaseBackoff:     50 * time.Millisecond,
		MaxBackoff:      200 * time.Millisecond,
	})
	caps := factoryhost.NewCapabilitiesBridge(h, factoryhost.CapabilitiesOptions{
		Agent: backend,
	})
	h.SetReverseHandlers(caps.ReverseHandlers())
	if _, err := h.LoadManifests(dir); err != nil {
		_ = h.Drain(context.Background())
		cleanupDir()
		return nil, err
	}
	if err := h.Configure(ctx, "factory", factoryv1.ConfigureParams{
		Enabled:              true,
		DataDir:              dir,
		SafetyPreset:         factoryv1.SafetyBalanced,
		AllowWorkerApprovals: true,
	}); err != nil {
		_ = h.Drain(context.Background())
		cleanupDir()
		return nil, err
	}
	if err := h.Call(ctx, "factory", factoryv1.MethodFactoryRegister, map[string]any{
		"factory_id":             "fac-tear-gates",
		"name":                   "Tear Gates Factory",
		"allow_worker_approvals": true,
	}, nil); err != nil {
		_ = h.Drain(context.Background())
		cleanupDir()
		return nil, err
	}

	return &factoryGatesTarget{
		dir:        dir,
		ownDir:     ownDir,
		dbPath:     filepath.Join(dir, "factory", "control.db"),
		gateFacDir: gateFacDir,
		parFacDir:  parFacDir,
		bug:        req.Bug,
		host:       h,
		caps:       caps,
		adapter:    ad,
		runToA:     make(map[string]string),
		aToRun:     make(map[string]string),
		apprToA:    make(map[string]string),
		aToAppr:    make(map[string]string),
	}, nil
}

func (t *factoryGatesTarget) aliasRun(id string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.runToA[id]; ok {
		return a
	}
	t.runSeq++
	a := fmt.Sprintf("r%d", t.runSeq)
	t.runToA[id] = a
	t.aToRun[a] = id
	return a
}

func (t *factoryGatesTarget) resolveRun(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.aToRun[alias]
}

func (t *factoryGatesTarget) aliasAppr(id string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.apprToA[id]; ok {
		return a
	}
	t.apprSeq++
	a := fmt.Sprintf("a%d", t.apprSeq)
	t.apprToA[id] = a
	t.aToAppr[a] = id
	return a
}

func (t *factoryGatesTarget) resolveAppr(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.aToAppr[alias]
}

func (t *factoryGatesTarget) checkBusy(err error) bool {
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

func (t *factoryGatesTarget) openRO() (*sql.DB, error) {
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

func (t *factoryGatesTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a factoryGatesAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "start_gate_run":
		var res struct {
			RunID  string `json:"run_id"`
			Status string `json:"status"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
			"factory_id":   "fac-tear-gates",
			"root_dir":     t.gateFacDir,
			"work_dir":     t.dir,
			"execute_sync": true,
		}, &res)
		if err != nil {
			return factoryGatesReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.checkBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryGatesReply{
			OK:        true,
			RunAlias:  t.aliasRun(res.RunID),
			RunStatus: res.Status,
		}, nil

	case "start_parallel_run":
		t.adapter.mu.Lock()
		t.adapter.failBranch = a.FailBranchID
		t.adapter.mu.Unlock()
		var res struct {
			RunID  string `json:"run_id"`
			Status string `json:"status"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryRunStart, map[string]any{
			"factory_id":   "fac-tear-gates",
			"root_dir":     t.parFacDir,
			"work_dir":     t.dir,
			"execute_sync": true,
		}, &res)
		t.adapter.mu.Lock()
		t.adapter.failBranch = ""
		t.adapter.mu.Unlock()
		if err != nil {
			return factoryGatesReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.checkBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryGatesReply{
			OK:        true,
			RunAlias:  t.aliasRun(res.RunID),
			RunStatus: res.Status,
		}, nil

	case "create_l1_tool_approval":
		t.mu.Lock()
		t.l1Seq++
		aid := fmt.Sprintf("tear-l1-%d", t.l1Seq)
		t.mu.Unlock()
		rwDB, err := sql.Open("sqlite", "file:"+filepath.ToSlash(t.dbPath)+"?_pragma=busy_timeout(3000)&_pragma=mmap_size(0)")
		if err != nil {
			return factoryGatesReply{OK: false, BusyError: t.checkBusy(err), Error: sanitizeFactoryError(t.dir, err.Error())}, nil
		}
		nowMS := time.Now().UnixMilli()
		_, err = rwDB.ExecContext(
			ctx,
			`INSERT INTO approvals (
			     id, factory_id, gate_name, type, risk_level, status, required_quorum,
			     records_jsonb, payload_jsonb, created_at_ms, updated_at_ms
			 ) VALUES (?, 'fac-tear-gates', 'tool_l1', 'tool_confirmation', 'L1', 'pending', 1,
			           jsonb('[]'), jsonb('{"title":"L1 tool"}'), ?, ?)`,
			aid, nowMS, nowMS,
		)
		_ = rwDB.Close()
		if err != nil {
			return factoryGatesReply{OK: false, BusyError: t.checkBusy(err), Error: sanitizeFactoryError(t.dir, err.Error())}, nil
		}
		return factoryGatesReply{OK: true, ApprAlias: t.aliasAppr(aid)}, nil

	case "gate_vote":
		aid := t.resolveAppr(a.ApprAlias)
		if aid == "" {
			return factoryGatesReply{OK: false, StatusCode: 404, Error: "unknown approval alias"}, nil
		}
		caller := factoryv1.CallerHumanDesktop
		if a.Caller == "bot" {
			caller = factoryv1.CallerBot
		}
		if t.bug == "plant_bot_l3_bypass" && a.Caller == "bot" {
			caller = factoryv1.CallerHumanDesktop
		}
		risk := factoryv1.RiskL3
		if a.SpoofL1 {
			risk = factoryv1.RiskL1
		}
		params := factoryv1.ApprovalDecideParams{
			ApprovalID: aid,
			Decision:   factoryv1.ApprovalDecision(a.Decision),
			RiskLevel:  risk,
			CallerKind: caller,
			Actor:      a.Actor,
		}
		if !a.SpoofL1 {
			if err := factoryhost.GuardApprovalDecision(params); err != nil {
				return factoryGatesReply{
					OK:         false,
					StatusCode: factoryhost.StatusCode(err),
					Error:      sanitizeFactoryError(t.dir, err.Error()),
				}, nil
			}
		}
		var out struct {
			Status           string `json:"status"`
			ApprovedCount    int    `json:"approved_count"`
			PendingMoreVotes bool   `json:"pending_more_votes"`
			RunResumed       bool   `json:"run_resumed"`
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryApprovalDecide, params, &out)
		if err != nil {
			return factoryGatesReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.checkBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryGatesReply{
			OK:               true,
			ApprovalStatus:   out.Status,
			ApprovedCount:    out.ApprovedCount,
			PendingMoreVotes: out.PendingMoreVotes,
			RunResumed:       out.RunResumed,
		}, nil

	case "cancel_run":
		rid := t.resolveRun(a.RunAlias)
		if rid == "" {
			return factoryGatesReply{OK: false, StatusCode: 404, Error: "unknown run alias"}, nil
		}
		err := t.host.Call(ctx, "factory", factoryv1.MethodFactoryRunCancel, map[string]any{
			"run_id": rid,
			"reason": "tear_cancel",
		}, nil)
		if err != nil {
			return factoryGatesReply{
				OK:         false,
				StatusCode: factoryhost.StatusCode(err),
				BusyError:  t.checkBusy(err),
				Error:      sanitizeFactoryError(t.dir, err.Error()),
			}, nil
		}
		return factoryGatesReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown factory_gates_parallel op %q", a.Op)
	}
}

func (t *factoryGatesTarget) Observe(ctx context.Context) (any, error) {
	t.waitIdleRuns(ctx)

	db, err := t.openRO()
	if err != nil {
		return nil, err
	}
	defer db.Close()

	snap := factoryGatesSnap{
		Runs:             []factoryGatesRunSnap{},
		PendingApprovals: []factoryGatesApprSnap{},
		BusyErrors:       t.busyErrors.Load(),
	}

	rows, err := db.QueryContext(ctx, `SELECT id, status FROM blueprint_runs ORDER BY created_at_ms ASC, id ASC`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, st string
		if err := rows.Scan(&id, &st); err != nil {
			rows.Close()
			return nil, err
		}
		snap.Runs = append(snap.Runs, factoryGatesRunSnap{Alias: t.aliasRun(id), Status: st})
	}
	rows.Close()

	apRows, err := db.QueryContext(
		ctx,
		`SELECT id, risk_level, status, json(records_jsonb) FROM approvals ORDER BY created_at_ms ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	for apRows.Next() {
		var id, risk, st, recJSON string
		if err := apRows.Scan(&id, &risk, &st, &recJSON); err != nil {
			apRows.Close()
			return nil, err
		}
		var recs []struct {
			Actor string `json:"actor"`
		}
		_ = json.Unmarshal([]byte(recJSON), &recs)
		seenActors := make(map[string]bool, len(recs))
		dup := false
		for _, r := range recs {
			key := strings.ToLower(strings.TrimSpace(r.Actor))
			if seenActors[key] {
				dup = true
			}
			seenActors[key] = true
		}
		if dup {
			snap.DoubleVoteApprovalCount++
		}
		if st == "pending" {
			snap.PendingApprovals = append(snap.PendingApprovals, factoryGatesApprSnap{
				Alias:     t.aliasAppr(id),
				RiskLevel: risk,
				Status:    st,
				VoteCount: len(recs),
			})
		}
	}
	apRows.Close()

	sort.Slice(snap.PendingApprovals, func(i, j int) bool {
		return snap.PendingApprovals[i].Alias < snap.PendingApprovals[j].Alias
	})

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM blueprint_runs br
		WHERE br.status = 'waiting_human'
		  AND EXISTS (SELECT 1 FROM stage_runs sr WHERE sr.blueprint_run_id = br.id AND sr.status = 'running')
	`).Scan(&snap.WaitingHumanWithRunningStageCount)

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM approvals a
		JOIN blueprint_runs br ON br.id = a.blueprint_run_id
		WHERE a.status = 'pending' AND br.status IN ('cancelled', 'succeeded', 'failed')
	`).Scan(&snap.OrphanPendingApprovalCount)

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM approvals
		WHERE risk_level = 'L3' AND status IN ('approved', 'rejected')
		  AND (decision_channel = 'bot' OR decided_by_user_id LIKE 'bot:%')
	`).Scan(&snap.BotDecidedL3Count)

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM stage_runs sr
		JOIN blueprint_runs br ON br.id = sr.blueprint_run_id
		WHERE br.status = 'cancelled' AND sr.status = 'failed'
	`).Scan(&snap.CancelledRunWithFailedStageCount)

	_ = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM (
			SELECT parent_stage_run_id, branch_index
			FROM stage_runs
			WHERE parent_stage_run_id IS NOT NULL AND branch_index IS NOT NULL AND status = 'succeeded'
			GROUP BY parent_stage_run_id, branch_index
			HAVING COUNT(*) > 1
		)
	`).Scan(&snap.DuplicateSucceededBranchCount)

	return snap, nil
}

func (t *factoryGatesTarget) waitIdleRuns(ctx context.Context) {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		db, err := t.openRO()
		if err != nil {
			return
		}
		var active int
		_ = db.QueryRowContext(ctx, `SELECT COUNT(*) FROM blueprint_runs WHERE status IN ('queued', 'running')`).Scan(&active)
		_ = db.Close()
		if active == 0 {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (t *factoryGatesTarget) Close() error {
	if t.host != nil {
		_ = t.host.Drain(context.Background())
	}
	if t.caps != nil {
		t.caps.DetachAll()
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return nil
}
