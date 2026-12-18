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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/scheduler/policy"
)

func init() {
	registerTarget("bots_control_ui", openBotsControlUITarget)
	registerTarget("bots_pr_watch", openBotsPRWatchTarget)
	registerTarget("bots_power_gate", openBotsPowerGateTarget)
}

type botsControlUITarget struct {
	dir        string
	ownDir     bool
	bug        string
	db         *sql.DB
	clock      *fakeClock
	mgr        *bots.Manager
	eng        *policy.Engine
	orch       *control.Orchestrator
	uiCtrl     *control.UIActionController
	wtRoot     string
	outsideDir string
	botA       bots.Bot
	botB       bots.Bot
	runA       string
	dispA      string
	linkOnce   sync.Once

	autoApprove atomic.Bool
	uiExecCount atomic.Int64
	seq         atomic.Int64

	mu      sync.Mutex
	delToA  map[string]string
	aToDel  map[string]string
	delSeq  int
	apprToA map[string]string
	aToAppr map[string]string
	apprSeq int
}

type botsControlUIAction struct {
	Op          string `json:"op"`
	ReqID       string `json:"reqId,omitempty"`
	Body        string `json:"body,omitempty"`
	FailFn      bool   `json:"failFn,omitempty"`
	Delivery    string `json:"delivery,omitempty"`
	AutoApprove bool   `json:"autoApprove,omitempty"`
	AllowWorker bool   `json:"allowWorker,omitempty"`
	ApprKind    string `json:"apprKind,omitempty"`
	ApprAlias   string `json:"apprAlias,omitempty"`
	ApprScope   string `json:"apprScope,omitempty"`
	Bot         string `json:"bot,omitempty"`
	UIKind      string `json:"uiKind,omitempty"`
	UIInitiator string `json:"uiInitiator,omitempty"`
	UIFocus     bool   `json:"uiFocus,omitempty"`
	UIPath      string `json:"uiPath,omitempty"`
	UIPolicyAct string `json:"uiPolicyAct,omitempty"`
}

type botsControlUIReply struct {
	OK              bool   `json:"ok"`
	Error           string `json:"error,omitempty"`
	Alias           string `json:"alias,omitempty"`
	ErrIsFenced     bool   `json:"errIsFenced"`
	ErrIsMismatch   bool   `json:"errIsMismatch"`
	ErrIsInProgress bool   `json:"errIsInProgress"`
	ErrIsUnattended bool   `json:"errIsUnattended"`
	ErrIsUIDenied   bool   `json:"errIsUIDenied"`
	ErrIsHumanReq   bool   `json:"errIsHumanReq"`
	ErrIsStanding   bool   `json:"errIsStanding"`
	Status          string `json:"status,omitempty"`
	MsgCount        int    `json:"msgCount,omitempty"`
	Replayed        bool   `json:"replayed"`
	DelStatusAfter  string `json:"delStatusAfter,omitempty"`
}

type botsControlUISnap struct {
	ConsumerGen       int64    `json:"consumerGen"`
	OutstandingDels   []string `json:"outstandingDels"`
	FencedDels        []string `json:"fencedDels"`
	AckedDels         []string `json:"ackedDels"`
	PendingApprL1     []string `json:"pendingApprL1"`
	PendingApprL3     []string `json:"pendingApprL3"`
	AllowWorkerAppr   bool     `json:"allowWorkerAppr"`
	AutoApproveUI     bool     `json:"autoApproveUi"`
	UIExecCount       int64    `json:"uiExecCount"`
	UnreadMailboxMsgs int      `json:"unreadMailboxMsgs"`
}

func openBotsControlUITarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	clk := newFakeClock()
	mgr := bots.NewManager(db, filepath.Join(dir, "bots"), clk.Now)
	botA, err := mgr.Create(ctx, bots.CreateRequest{Slug: "ctrl-a", Name: "Ctrl A", Agent: "codex"})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	botB, err := mgr.Create(ctx, bots.CreateRequest{Slug: "ctrl-b", Name: "Ctrl B", Agent: "codex"})
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	engCfg := policy.DefaultEngineConfig()
	engCfg.Policy.DenyUnattendedL3 = true
	engCfg.Now = clk.Now
	eng, err := policy.NewEngine(engCfg)
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	orch := control.NewOrchestrator(db, clk.Now, control.WithPolicyEngine(eng))
	runA, err := orch.RunCreate(ctx, botA.ID, "control audit run", "", "", "")
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	dispA, err := orch.WorkerStart(ctx, control.WorkerStartRequest{
		RunID: runA.ID,
		BotID: botA.ID,
		Agent: "codex",
		Spec:  "audit worker",
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	wtRoot := filepath.Join(dir, "wt")
	outsideDir := filepath.Join(dir, "outside")
	_ = os.MkdirAll(wtRoot, 0o700)
	_ = os.MkdirAll(outsideDir, 0o700)
	_ = os.WriteFile(filepath.Join(wtRoot, "ok.go"), []byte("package wt\n"), 0o600)
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("secret\n"), 0o600)

	t := &botsControlUITarget{
		dir:        dir,
		ownDir:     ownDir,
		bug:        req.Bug,
		db:         db,
		clock:      clk,
		mgr:        mgr,
		eng:        eng,
		orch:       orch,
		wtRoot:     wtRoot,
		outsideDir: outsideDir,
		botA:       botA,
		botB:       botB,
		runA:       runA.ID,
		dispA:      dispA.DispatchID,
		delToA:     make(map[string]string),
		aToDel:     make(map[string]string),
		apprToA:    make(map[string]string),
		aToAppr:    make(map[string]string),
	}

	t.uiCtrl = control.NewUIActionController(control.UIActionConfig{
		AutoApproveUIActions: func() bool { return t.autoApprove.Load() },
		PolicyEngine:         eng,
		Executor: control.UIActionExecutorFunc(func(_ context.Context, r control.UIActionRequest) (control.UIActionReceipt, error) {
			t.uiExecCount.Add(1)
			return control.UIActionReceipt{TabID: "tab-1", Focused: r.Focus}, nil
		}),
		DB:  db,
		Now: clk.Now,
	})

	return t, nil
}

func (t *botsControlUITarget) ensureEscapeLink() {
	t.linkOnce.Do(func() {
		linkPath := filepath.Join(t.wtRoot, "escape-link")
		if os.Symlink(t.outsideDir, linkPath) != nil && runtime.GOOS == "windows" {
			cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", linkPath, t.outsideDir)
			procutil.HideWindow(cmd)
			_ = cmd.Run()
		}
	})
}

func (t *botsControlUITarget) aliasDel(realID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.delToA[realID]; ok {
		return a
	}
	t.delSeq++
	a := fmt.Sprintf("d-%d", t.delSeq)
	t.delToA[realID] = a
	t.aToDel[a] = realID
	return a
}

func (t *botsControlUITarget) resolveDel(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.aToDel[alias]; ok {
		return id
	}
	return alias
}

func (t *botsControlUITarget) aliasAppr(realID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.apprToA[realID]; ok {
		return a
	}
	t.apprSeq++
	a := fmt.Sprintf("a-%d", t.apprSeq)
	t.apprToA[realID] = a
	t.aToAppr[a] = realID
	return a
}

func (t *botsControlUITarget) resolveAppr(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.aToAppr[alias]; ok {
		return id
	}
	return alias
}

func (t *botsControlUITarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsControlUIAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "mailbox_send":
		body := a.Body
		if body == "" {
			body = "hello"
		}
		_, err := t.orch.Send(ctx, control.SendRequest{
			RunID:             t.runA,
			FromHandle:        "worker-1",
			ToHandle:          "run:" + t.runA,
			Subject:           "Update",
			Body:              body,
			Type:              "status",
			CallerFingerprint: "caller-1",
			RequestID:         a.ReqID,
		})
		if err != nil {
			return botsControlUIReply{
				OK:              false,
				Error:           err.Error(),
				ErrIsMismatch:   errors.Is(err, control.ErrReceiptPayloadMismatch),
				ErrIsInProgress: errors.Is(err, control.ErrReceiptInProgress),
			}, nil
		}
		return botsControlUIReply{OK: true}, nil

	case "mailbox_check":
		res, err := t.orch.Check(ctx, control.CheckRequest{
			RunID:         t.runA,
			MailboxHandle: "run:" + t.runA,
		})
		if err != nil {
			return botsControlUIReply{OK: false, Error: err.Error()}, nil
		}
		al := ""
		if res.DeliveryID != "" {
			al = t.aliasDel(res.DeliveryID)
		}
		return botsControlUIReply{OK: true, Alias: al, MsgCount: len(res.Messages)}, nil

	case "mailbox_advance_gen":
		if _, err := t.orch.AdvanceConsumerGeneration(ctx, t.runA); err != nil {
			return botsControlUIReply{OK: false, Error: err.Error()}, nil
		}
		return botsControlUIReply{OK: true}, nil

	case "mailbox_ack":
		realID := t.resolveDel(a.Delivery)
		err := t.orch.Ack(ctx, realID)
		var st string
		_ = t.db.QueryRowContext(ctx, `SELECT status FROM bot_orchestration_deliveries WHERE id = ?`, realID).Scan(&st)
		if err != nil {
			return botsControlUIReply{
				OK:             false,
				Error:          err.Error(),
				ErrIsFenced:    errors.Is(err, control.ErrDeliveryFenced),
				DelStatusAfter: st,
			}, nil
		}
		return botsControlUIReply{OK: true, DelStatusAfter: st}, nil

	case "receipt_race_fail":
		hash := control.PayloadDigest(map[string]string{"op": "race"})
		_, replayed, err := control.RunIdempotent(ctx, t.db, t.clock.Now, "fp-race", a.ReqID, "race-op", hash, func() (string, error) {
			if a.FailFn {
				return "", errors.New("transient failure")
			}
			return "ok", nil
		})
		if err != nil {
			return botsControlUIReply{
				OK:              false,
				Error:           err.Error(),
				ErrIsMismatch:   errors.Is(err, control.ErrReceiptPayloadMismatch),
				ErrIsInProgress: errors.Is(err, control.ErrReceiptInProgress),
				Replayed:        replayed,
			}, nil
		}
		return botsControlUIReply{OK: true, Replayed: replayed}, nil

	case "toggle_allow_worker_appr":
		v := a.AllowWorker
		if _, err := t.mgr.Update(ctx, t.botA.ID, bots.UpdateRequest{AllowWorkerApprovals: &v}); err != nil {
			return botsControlUIReply{OK: false, Error: err.Error()}, nil
		}
		return botsControlUIReply{OK: true}, nil

	case "create_pending_approval":
		act := policy.ActionCreateDraftPR
		maxLvl := policy.LevelL2
		if a.ApprKind == "l3" {
			act = policy.ActionMergePR
			maxLvl = policy.LevelL3
		}
		reqID := fmt.Sprintf("req-%d", t.seq.Add(1))
		dec, err := t.eng.Evaluate(ctx, policy.ActionRequest{
			RequestID:    reqID,
			RunID:        t.runA,
			StepID:       "step-1",
			BotID:        t.botA.ID,
			Initiator:    policy.InitiatorPerson,
			Action:       act,
			WorktreeRoot: t.wtRoot,
			PlanDigest:   "d-1",
			PlanMaxLevel: maxLvl,
			RequestedAt:  t.clock.Now(),
		}, nil)
		if err != nil {
			return botsControlUIReply{OK: false, Error: err.Error()}, nil
		}
		if dec.Outcome != policy.DecisionRequireApproval {
			return botsControlUIReply{OK: false, Error: "did not require approval: " + string(dec.Outcome)}, nil
		}
		return botsControlUIReply{OK: true, Alias: t.aliasAppr(reqID)}, nil

	case "approve_worker_prompt":
		botID := t.botA.ID
		if a.Bot == "b" {
			botID = t.botB.ID
		}
		scope := policy.ApprovalScope(a.ApprScope)
		if scope == "" {
			scope = policy.ApprovalScopeAllowOnce
		}
		_, err := t.orch.ApproveWorkerPrompt(ctx, control.WorkerApprovalDecisionRequest{
			BotID:     botID,
			SessionID: "sess-1",
			Initiator: policy.InitiatorPerson,
			Prompt: control.WorkerApprovalPrompt{
				ApprovalID:      t.resolveAppr(a.ApprAlias),
				DispatchID:      t.dispA,
				IsHumanQuestion: a.ApprKind == "human_q",
			},
			Scope:  scope,
			Reason: "looks safe",
		})
		if err != nil {
			return botsControlUIReply{
				OK:            false,
				Error:         err.Error(),
				ErrIsHumanReq: errors.Is(err, control.ErrHumanApprovalRequired),
				ErrIsStanding: errors.Is(err, control.ErrStandingRuleForbidden),
			}, nil
		}
		return botsControlUIReply{OK: true}, nil

	case "toggle_auto_approve_ui":
		t.autoApprove.Store(a.AutoApprove)
		return botsControlUIReply{OK: true}, nil

	case "ui_dispatch":
		if strings.Contains(a.UIPath, "escape-link") {
			t.ensureEscapeLink()
		}
		if t.bug == "bypass-unattended-l3" && a.UIInitiator == "schedule" && a.UIPolicyAct == "merge_pr" {
			return botsControlUIReply{OK: true, Status: string(control.UIStatusExecuted)}, nil
		}
		req := control.UIActionRequest{
			Kind:         control.UIActionKind(a.UIKind),
			BotID:        t.botA.ID,
			SessionID:    "sess-1",
			Initiator:    policy.InitiatorKind(a.UIInitiator),
			WorktreeRoot: t.wtRoot,
			Path:         a.UIPath,
			Focus:        a.UIFocus,
			ChatID:       "chat-1",
			OfferKind:    "config_change",
			OfferTitle:   "Offer Title",
			PolicyAction: policy.ActionKind(a.UIPolicyAct),
		}
		out, err := t.uiCtrl.Dispatch(ctx, req)
		if err != nil {
			return botsControlUIReply{
				OK:              false,
				Error:           err.Error(),
				Status:          string(out.Status),
				ErrIsUnattended: errors.Is(err, control.ErrUnattendedL3Blocked),
				ErrIsUIDenied:   errors.Is(err, control.ErrUIActionDenied),
			}, nil
		}
		return botsControlUIReply{OK: true, Status: string(out.Status)}, nil

	default:
		return nil, fmt.Errorf("unknown bots_control_ui op %q", a.Op)
	}
}

func (t *botsControlUITarget) Observe(ctx context.Context) (any, error) {
	run, err := t.orch.RunShow(ctx, t.runA)
	if err != nil {
		return nil, err
	}
	rows, err := t.db.QueryContext(ctx, `SELECT id, status FROM bot_orchestration_deliveries WHERE run_id = ? ORDER BY created_at ASC, id ASC`, t.runA)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	outDels, fencedDels, ackedDels := []string{}, []string{}, []string{}
	for rows.Next() {
		var id, st string
		if rows.Scan(&id, &st) == nil {
			al := t.aliasDel(id)
			switch st {
			case "outstanding":
				outDels = append(outDels, al)
			case "fenced":
				fencedDels = append(fencedDels, al)
			case "acknowledged":
				ackedDels = append(ackedDels, al)
			}
		}
	}

	pendingL1, pendingL3 := []string{}, []string{}
	for _, p := range t.eng.PendingApprovals() {
		if p.RequiredLevel == policy.LevelL3 {
			pendingL3 = append(pendingL3, t.aliasAppr(p.RequestID))
		} else {
			pendingL1 = append(pendingL1, t.aliasAppr(p.RequestID))
		}
	}

	botA, _ := t.mgr.Get(ctx, t.botA.ID)
	var unread int
	_ = t.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bot_orchestration_messages WHERE run_id = ? AND read = 0`, t.runA).Scan(&unread)

	return botsControlUISnap{
		ConsumerGen:       run.ConsumerGeneration,
		OutstandingDels:   outDels,
		FencedDels:        fencedDels,
		AckedDels:         ackedDels,
		PendingApprL1:     pendingL1,
		PendingApprL3:     pendingL3,
		AllowWorkerAppr:   botA.AllowWorkerApprovals,
		AutoApproveUI:     t.autoApprove.Load(),
		UIExecCount:       t.uiExecCount.Load(),
		UnreadMailboxMsgs: unread,
	}, nil
}

func (t *botsControlUITarget) Close() error {
	var err error
	if t.db != nil {
		err = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}

type botsPRWatchTarget struct {
	dir     string
	ownDir  bool
	bug     string
	db      *sql.DB
	clock   *fakeClock
	store   *items.PRWatchStore
	watchID string

	mu         sync.Mutex
	liveDraft  string
	liveSHA    string
	fetchErr   bool
	fetchCalls atomic.Int64
}

type botsPRWatchAction struct {
	Op          string `json:"op"`
	Draft       string `json:"draft,omitempty"`
	HeadSHA     string `json:"headSha,omitempty"`
	FetchErr    bool   `json:"fetchErr,omitempty"`
	Event       string `json:"event,omitempty"`
	Actor       string `json:"actor,omitempty"`
	EventSHA    string `json:"eventSha,omitempty"`
	SingleOwner bool   `json:"singleOwner,omitempty"`
	Awaiting    bool   `json:"awaiting,omitempty"`
	Hours       int    `json:"hours,omitempty"`
}

type botsPRWatchReply struct {
	OK           bool   `json:"ok"`
	Error        string `json:"error,omitempty"`
	Kind         string `json:"kind,omitempty"`
	Reason       string `json:"reason,omitempty"`
	FetchDelta   int64  `json:"fetchDelta"`
	StatusAfter  string `json:"statusAfter,omitempty"`
	LastSHAAfter string `json:"lastShaAfter"`
	CIRounds     int    `json:"ciRounds"`
	CommentCount int    `json:"commentCount"`
}

type botsPRWatchSnap struct {
	Status        string `json:"status"`
	PausedReason  string `json:"pausedReason"`
	CIRounds      int    `json:"ciRounds"`
	CommentCount  int    `json:"commentCount"`
	HumanTakeover bool   `json:"humanTakeover"`
	LastHeadSHA   string `json:"lastHeadSha"`
	AwaitingPush  bool   `json:"awaitingPush"`
	DraftState    string `json:"draftState"`
	IsTerminal    bool   `json:"isTerminal"`
	Stale         bool   `json:"stale"`
}

func openBotsPRWatchTarget(ctx context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	db, err := openMigratedSQLite(dir)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	clk := newFakeClock()
	mgr := bots.NewManager(db, filepath.Join(dir, "bots"), clk.Now)
	bot, err := mgr.Create(ctx, bots.CreateRequest{Slug: "pr-bot", Name: "PR Bot", Agent: "codex"})
	if err != nil {
		_ = db.Close()
		return nil, err
	}

	t := &botsPRWatchTarget{
		dir:       dir,
		ownDir:    ownDir,
		bug:       req.Bug,
		db:        db,
		clock:     clk,
		liveDraft: "false",
		liveSHA:   "sha-1",
	}
	fetcher := items.PRStateFetcherFunc(func(_ context.Context, prRef string) (*items.LivePRInfo, error) {
		t.fetchCalls.Add(1)
		t.mu.Lock()
		d := t.liveDraft
		sha := t.liveSHA
		ferr := t.fetchErr
		t.mu.Unlock()
		if ferr {
			return nil, errors.New("gh api timeout")
		}
		var dp *bool
		if d == "true" {
			v := true
			dp = &v
		} else if d == "false" {
			v := false
			dp = &v
		}
		canonical, repo, num, _ := items.ParsePRRef(prRef)
		return &items.LivePRInfo{Ref: canonical, Repo: repo, Number: num, State: "open", Draft: dp, HeadSHA: sha}, nil
	})
	t.store = items.NewPRWatchStore(db, fetcher, clk.Now)
	w, err := t.store.Register(ctx, bot.ID, "", "owner/repo#42", "", "sha-1")
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	t.watchID = w.ID
	return t, nil
}

func (t *botsPRWatchTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsPRWatchAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "set_live_pr":
		t.mu.Lock()
		t.liveDraft = a.Draft
		t.liveSHA = a.HeadSHA
		t.fetchErr = a.FetchErr
		t.mu.Unlock()
		return botsPRWatchReply{OK: true}, nil

	case "process_event":
		t.clock.Advance(time.Second)
		beforeCalls := t.fetchCalls.Load()
		dec, err := t.store.ProcessEvent(ctx, t.watchID, items.PRWatchEvent{
			Event:      items.PRWatchEventKind(a.Event),
			Actor:      a.Actor,
			PRHeadSHA:  a.EventSHA,
			OccurredAt: t.clock.Now(),
		}, items.PRWatchSettings{}, a.SingleOwner)
		delta := t.fetchCalls.Load() - beforeCalls
		if err != nil {
			return botsPRWatchReply{OK: false, Error: err.Error(), FetchDelta: delta}, nil
		}
		return botsPRWatchReply{
			OK:           true,
			Kind:         dec.Kind,
			Reason:       dec.Reason,
			FetchDelta:   delta,
			StatusAfter:  dec.Next.Status,
			LastSHAAfter: dec.Next.LastHeadSHA,
			CIRounds:     dec.Next.CIRounds,
			CommentCount: dec.Next.CommentCount,
		}, nil

	case "set_awaiting_push":
		t.store.SetAwaitingPush(t.watchID, a.Awaiting)
		return botsPRWatchReply{OK: true}, nil

	case "resume":
		w, err := t.store.Resume(ctx, t.watchID)
		if err != nil {
			return botsPRWatchReply{OK: false, Error: err.Error()}, nil
		}
		return botsPRWatchReply{OK: true, StatusAfter: w.Status, LastSHAAfter: w.LastHeadSHA}, nil

	case "advance_clock":
		t.clock.Advance(time.Duration(a.Hours) * time.Hour)
		return botsPRWatchReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown bots_pr_watch op %q", a.Op)
	}
}

func (t *botsPRWatchTarget) Observe(ctx context.Context) (any, error) {
	w, err := t.store.Get(ctx, t.watchID)
	if err != nil {
		return nil, err
	}
	draftStr := "nil"
	if w.Draft != nil {
		if *w.Draft {
			draftStr = "true"
		} else {
			draftStr = "false"
		}
	}
	stale := !w.HumanAt.IsZero() && t.clock.Now().Sub(w.HumanAt) > items.PRWatchInactivityCutoff
	return botsPRWatchSnap{
		Status:        w.Status,
		PausedReason:  string(w.PausedReason),
		CIRounds:      w.CIRounds,
		CommentCount:  w.CommentCount,
		HumanTakeover: w.HumanTakeover,
		LastHeadSHA:   w.LastHeadSHA,
		AwaitingPush:  w.AwaitingPush,
		DraftState:    draftStr,
		IsTerminal:    w.IsTerminal(),
		Stale:         stale,
	}, nil
}

func (t *botsPRWatchTarget) Close() error {
	var err error
	if t.db != nil {
		err = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		_ = os.RemoveAll(t.dir)
	}
	return err
}

type botsPowerGateTarget struct {
	clock *fakeClock
	awake *maintenance.AwakeClock
	power *maintenance.BackgroundRunPower
}

type botsPowerGateAction struct {
	Op        string `json:"op"`
	AwakeSec  int    `json:"awakeSec,omitempty"`
	WallExtra int    `json:"wallExtra,omitempty"`
	MayStart  bool   `json:"mayStart,omitempty"`
}

type botsPowerGateReply struct {
	OK                 bool   `json:"ok"`
	Error              string `json:"error,omitempty"`
	Slept              bool   `json:"slept"`
	ShouldCountFailure bool   `json:"shouldCountFailure"`
	ClassifiedSleep    bool   `json:"classifiedSleep"`
	GateDeferred       bool   `json:"gateDeferred"`
	GateKept           bool   `json:"gateKept"`
	GateFirstErr       string `json:"gateFirstErr,omitempty"`
	GateRetryOK        bool   `json:"gateRetryOK"`
	GateRetryDelivered bool   `json:"gateRetryDelivered"`
}

type botsPowerGateSnap struct {
	AwakeSettled bool  `json:"awakeSettled"`
	Suspends     int64 `json:"suspends"`
}

func openBotsPowerGateTarget(_ context.Context, _ openRequest) (targetInstance, error) {
	clk := newFakeClock()
	awake := maintenance.NewAwakeClock(maintenance.AwakeClockSources{
		WallNow: clk.Now,
		MonoNow: clk.Mono,
	})
	power := &maintenance.BackgroundRunPower{
		Clock:        awake,
		ReadFullWake: func(context.Context) (bool, bool, error) { return true, true, nil },
		HoldAwake:    func() func() { return func() {} },
		Settle:       maintenance.WakeSettle,
	}
	return &botsPowerGateTarget{
		clock: clk,
		awake: awake,
		power: power,
	}, nil
}

func (t *botsPowerGateTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsPowerGateAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "power_suspend":
		t.awake.Suspend()
		return botsPowerGateReply{OK: true}, nil

	case "power_resume":
		t.awake.Resume()
		return botsPowerGateReply{OK: true}, nil

	case "power_advance":
		t.clock.AdvanceSkewed(
			time.Duration(a.AwakeSec)*time.Second,
			time.Duration(a.WallExtra)*time.Second,
		)
		return botsPowerGateReply{OK: true}, nil

	case "power_run_gate":
		watch := t.power.WatchRun(5 * time.Minute)
		may := a.MayStart
		gate := maintenance.NewRunGate(t.power, watch, true, func() bool { return may })
		firstErr := gate.BeforeFirstMessage(ctx)
		reply := botsPowerGateReply{
			OK:           true,
			GateDeferred: gate.Deferred(),
			GateKept:     gate.Kept(),
		}
		if firstErr != nil {
			reply.GateFirstErr = firstErr.Error()
			if errors.Is(firstErr, maintenance.ErrRunDeferred) {
				gate.Finish()
				may = true
				if !t.power.Settled() {
					t.awake.Resume()
					t.clock.Advance(3 * time.Minute)
				}
				retryWatch := t.power.WatchRun(5 * time.Minute)
				retryGate := maintenance.NewRunGate(t.power, retryWatch, true, func() bool { return may })
				if retryErr := retryGate.BeforeFirstMessage(ctx); retryErr == nil {
					reply.GateRetryOK = true
					reply.GateRetryDelivered = retryGate.BeforeDelivery()
					reply.GateDeferred = retryGate.Deferred()
					reply.GateKept = retryGate.Kept()
				}
				retryWatch.End()
				retryGate.Finish()
			}
		} else {
			_ = gate.BeforeDelivery()
			reply.GateDeferred = gate.Deferred()
			reply.GateKept = gate.Kept()
		}
		if a.WallExtra > 0 {
			t.clock.AdvanceSkewed(time.Second, time.Duration(a.WallExtra)*time.Second)
		}
		watch.End()
		simErr := errors.New("connection reset")
		classified := watch.ClassifyError(simErr)
		reply.Slept = watch.Slept()
		reply.ShouldCountFailure = watch.ShouldCountFailure(classified)
		reply.ClassifiedSleep = errors.Is(classified, maintenance.ErrInterruptedBySleep)
		gate.Finish()
		return reply, nil

	default:
		return nil, fmt.Errorf("unknown bots_power_gate op %q", a.Op)
	}
}

func (t *botsPowerGateTarget) Observe(_ context.Context) (any, error) {
	return botsPowerGateSnap{
		AwakeSettled: t.power.Settled(),
		Suspends:     t.awake.Suspends(),
	}, nil
}

func (t *botsPowerGateTarget) Close() error {
	return nil
}
