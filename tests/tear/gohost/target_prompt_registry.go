package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat"
	"github.com/Rycen7822/NeoWarp/internal/chat/adapters"
	"github.com/Rycen7822/NeoWarp/internal/chat/catalog"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func init() {
	registerTarget("prompt_registry_rules", openPromptRegistryTarget)
}

type prCountingAdapter struct {
	mu     sync.Mutex
	opens  int
	closed atomic.Int32
}

func (a *prCountingAdapter) Descriptor() rpcv1.AgentDescriptor {
	return rpcv1.AgentDescriptor{AdapterID: "tear-pr-fake", Provider: "claude"}
}

func (a *prCountingAdapter) ProbeModels(_ context.Context, _ catalog.Scope) (catalog.ProbeResult, error) {
	return catalog.ProbeResult{DefaultModel: "fake-model"}, nil
}

func (a *prCountingAdapter) Open(_ context.Context, _ adapters.SessionConfig) (adapters.LiveSession, error) {
	a.mu.Lock()
	a.opens++
	id := fmt.Sprintf("pr-prov-%d", a.opens)
	a.mu.Unlock()
	return &prCountingSession{id: id, closed: &a.closed}, nil
}

func (a *prCountingAdapter) OpenCount() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opens
}

type prCountingSession struct {
	id     string
	closed *atomic.Int32
}

func (s *prCountingSession) SessionID() string                                  { return s.id }
func (s *prCountingSession) Send(context.Context, adapters.PromptRequest) error { return nil }
func (s *prCountingSession) Interrupt(context.Context) error                    { return nil }
func (s *prCountingSession) SetModel(context.Context, string, string) error     { return nil }
func (s *prCountingSession) SetPermissionMode(context.Context, adapters.PermissionMode) error {
	return nil
}
func (s *prCountingSession) Close(context.Context) error {
	s.closed.Add(1)
	return nil
}

type prWaiterOutcome struct {
	Done            bool   `json:"done"`
	Allow           bool   `json:"allow"`
	AllowForSession bool   `json:"allowForSession"`
	Cancel          bool   `json:"cancel"`
	Reason          string `json:"reason"`
	Err             string `json:"err"`
}

type prWaiterSlot struct {
	doneCh chan struct{}
	cancel context.CancelFunc
	out    prWaiterOutcome
}

type promptRegistryTarget struct {
	dir    string
	ownDir bool
	db     *sql.DB
	svc    *chat.Service
	reg    *chat.PromptRegistry
	adp    *prCountingAdapter
	clock  *fakeClock
	bug    string

	mu            sync.Mutex
	projA         string
	projAAlt      string
	projB         string
	waiters       map[string]*prWaiterSlot
	settledTimes  map[string]time.Time
	approvedRules map[string]bool
	sessionRules  map[string]string
	projectRules  map[string]string
	wg            sync.WaitGroup
}

func openPromptRegistryTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	adp := &prCountingAdapter{}
	reg := chat.NewPromptRegistry(db)
	reg.SetClock(clk.Now)

	t := &promptRegistryTarget{
		dir:           dir,
		ownDir:        ownDir,
		db:            db,
		reg:           reg,
		adp:           adp,
		clock:         clk,
		bug:           req.Bug,
		projA:         `D:\Work\ProjA`,
		projAAlt:      `d:/work/proja/`,
		projB:         `D:\Work\ProjB`,
		waiters:       make(map[string]*prWaiterSlot),
		settledTimes:  make(map[string]time.Time),
		approvedRules: make(map[string]bool),
		sessionRules:  make(map[string]string),
		projectRules:  make(map[string]string),
	}

	svc, err := chat.NewService(chat.ServiceOptions{
		DB:             db,
		AttachmentsDir: filepath.Join(dir, "att"),
		AdapterFactory: func(string) (adapters.Adapter, error) { return adp, nil },
	})
	if err != nil {
		reg.Close("init error")
		_ = db.Close()
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	t.svc = svc

	for _, s := range []chat.CreateSessionRequest{
		{ID: "s1", WorkspaceDir: t.projA, ProviderKind: "claude"},
		{ID: "s2", WorkspaceDir: t.projAAlt, ProviderKind: "claude"},
		{ID: "s_cold", WorkspaceDir: t.projB, ProviderKind: "claude"},
	} {
		if _, err := svc.CreateSession(ctx, s); err != nil {
			svc.Close()
			reg.Close("init error")
			_ = db.Close()
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}
	return t, nil
}

func (t *promptRegistryTarget) Close() error {
	t.mu.Lock()
	for _, w := range t.waiters {
		if w.cancel != nil {
			w.cancel()
		}
	}
	t.mu.Unlock()
	if t.reg != nil {
		t.reg.Close("trial closed")
	}
	if t.svc != nil {
		t.svc.Close()
	}
	t.wg.Wait()
	if t.db != nil {
		_ = t.db.Close()
	}
	if t.ownDir {
		return os.RemoveAll(t.dir)
	}
	return nil
}

func prRuleSpecKey(projectKey, toolName, pattern string) string {
	pk := chat.NormalizeProjectKey(projectKey)
	tk := strings.ToLower(strings.TrimSpace(toolName))
	pt := strings.TrimSpace(pattern)
	if pt == "" {
		pt = "*"
	}
	return pk + "|" + tk + "|" + pt
}

func prErrString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func (t *promptRegistryTarget) questionsForCase(kind string) []chat.PromptQuestion {
	switch kind {
	case "valid_dag":
		return []chat.PromptQuestion{
			{
				ID:       "mode",
				Required: true,
				Options: []chat.PromptOption{
					{ID: "fast", Label: "Fast"},
					{ID: "deep", Label: "Deep"},
				},
			},
			{
				ID:       "depth",
				Required: true,
				FreeText: true,
				When:     []chat.WhenCondition{{Key: "mode", Op: "eq", Value: "deep"}},
			},
			{
				ID:          "extras",
				MultiSelect: true,
				Options: []chat.PromptOption{
					{ID: "wal", Label: "WAL"},
					{ID: "fts", Label: "FTS"},
				},
				When: []chat.WhenCondition{{Key: "mode", Op: "neq", Value: "fast"}},
			},
		}
	case "self_ref":
		return []chat.PromptQuestion{
			{ID: "q1", When: []chat.WhenCondition{{Key: "q1", Op: "eq", Value: "a"}}},
		}
	case "forward_ref":
		return []chat.PromptQuestion{
			{ID: "q1", When: []chat.WhenCondition{{Key: "q2", Op: "eq", Value: "a"}}},
			{ID: "q2", FreeText: true},
		}
	case "cycle":
		return []chat.PromptQuestion{
			{ID: "a", When: []chat.WhenCondition{{Key: "b", Op: "eq", Value: "1"}}},
			{ID: "b", When: []chat.WhenCondition{{Key: "a", Op: "eq", Value: "1"}}},
		}
	case "bad_op":
		return []chat.PromptQuestion{
			{ID: "q1", FreeText: true},
			{ID: "q2", When: []chat.WhenCondition{{Key: "q1", Op: "contains", Value: "x"}}},
		}
	case "unknown_opt":
		return []chat.PromptQuestion{
			{ID: "q1", Options: []chat.PromptOption{{ID: "yes", Label: "Yes"}}},
			{ID: "q2", When: []chat.WhenCondition{{Key: "q1", Op: "eq", Value: "maybe"}}},
		}
	case "whitespace_id":
		return []chat.PromptQuestion{
			{
				ID:       " mode ",
				Required: true,
				Options:  []chat.PromptOption{{ID: "deep", Label: "Deep"}, {ID: "fast", Label: "Fast"}},
			},
			{
				ID:       "depth",
				Required: true,
				FreeText: true,
				When:     []chat.WhenCondition{{Key: " mode ", Op: "eq", Value: "deep"}},
			},
		}
	default:
		return nil
	}
}

func (t *promptRegistryTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var act struct {
		Op         string `json:"op"`
		PromptID   string `json:"promptId"`
		SessionID  string `json:"sessionId"`
		TurnID     string `json:"turnId"`
		Kind       string `json:"kind"`
		Tool       string `json:"tool"`
		Pattern    string `json:"pattern"`
		Cmd        string `json:"cmd"`
		L3         bool   `json:"l3"`
		WhenCase   string `json:"whenCase"`
		Decision   string `json:"decision"`
		Scope      string `json:"scope"`
		Feedback   string `json:"feedback"`
		AnswerMode string `json:"answerMode"`
		Minutes    int    `json:"minutes"`
	}
	if err := json.Unmarshal(raw, &act); err != nil {
		return nil, err
	}

	switch act.Op {
	case "prepare_when":
		qs := t.questionsForCase(act.WhenCase)
		_, err := t.reg.Prepare(chat.PendingPrompt{
			PromptID:  "prep-" + act.WhenCase,
			SessionID: "s1",
			Kind:      chat.PromptKindQuestion,
			Questions: qs,
		})
		res := map[string]any{
			"ok":          true,
			"whenCase":    act.WhenCase,
			"rejected":    err != nil,
			"isInvalid":   errors.Is(err, chat.ErrInvalidPrompt),
			"error":       prErrString(err),
			"evalMatches": true,
		}
		if err == nil && act.WhenCase == "whitespace_id" {
			evalTrimmed := chat.EvaluateWhen(qs[1], map[string][]string{"mode": {"deep"}}, nil, nil)
			res["evalMatches"] = evalTrimmed
		}
		return res, nil

	case "register":
		proj := t.projA
		if act.SessionID == "s2" {
			proj = t.projAAlt
		}
		p := chat.PendingPrompt{
			PromptID:       act.PromptID,
			SessionID:      act.SessionID,
			Epoch:          "epoch-1",
			TurnItemID:     act.TurnID,
			ToolName:       act.Tool,
			ActionPattern:  act.Pattern,
			CommandPreview: act.Cmd,
			ProjectKey:     proj,
			Kind:           chat.PromptKind(act.Kind),
		}
		if act.L3 {
			p.RiskLevel = "L3"
			p.SecurityWarning = "dangerous operation"
			p.RequiresUserInteraction = true
		}
		if p.Kind == chat.PromptKindQuestion || p.Kind == chat.PromptKindForm {
			p.Questions = t.questionsForCase("valid_dag")
			p.RequiresUserInteraction = true
		}

		_, existedInGet := t.reg.Get(p.PromptID)
		alreadyPending := false
		for _, x := range t.reg.ListPending("") {
			if x.PromptID == p.PromptID {
				alreadyPending = true
				break
			}
		}
		existedTerminalBefore := existedInGet && !alreadyPending

		prepared, err := t.reg.Prepare(p)
		if err != nil {
			return map[string]any{
				"ok":        true,
				"accepted":  false,
				"isInvalid": errors.Is(err, chat.ErrInvalidPrompt),
				"error":     err.Error(),
			}, nil
		}
		t.clock.Advance(time.Millisecond)
		prepared.CreatedAt = t.clock.Now()

		regPrompt, entry, err := t.reg.Register(prepared)
		if err != nil {
			return map[string]any{
				"ok":        true,
				"accepted":  false,
				"isInvalid": errors.Is(err, chat.ErrInvalidPrompt),
				"error":     err.Error(),
			}, nil
		}

		wctx, wcancel := context.WithCancel(context.Background())
		slot := &prWaiterSlot{doneCh: make(chan struct{}), cancel: wcancel}
		t.mu.Lock()
		t.waiters[regPrompt.PromptID] = slot
		t.mu.Unlock()

		t.wg.Add(1)
		go func() {
			defer t.wg.Done()
			defer close(slot.doneCh)
			dec, settled, _, werr := t.reg.Wait(wctx, entry)
			t.mu.Lock()
			slot.out = prWaiterOutcome{
				Done:            true,
				Allow:           dec.Allow,
				AllowForSession: dec.AllowForSession,
				Cancel:          dec.Cancel,
				Reason:          dec.Reason,
				Err:             prErrString(werr),
			}
			if settled.SettledAt != nil {
				t.settledTimes[regPrompt.PromptID] = *settled.SettledAt
			}
			t.mu.Unlock()
		}()

		return map[string]any{
			"ok":                    true,
			"accepted":              true,
			"promptId":              regPrompt.PromptID,
			"sessionId":             regPrompt.SessionID,
			"turnId":                regPrompt.TurnItemID,
			"existedTerminalBefore": existedTerminalBefore,
		}, nil

	case "resolve":
		beforeSnap, existedBefore := t.reg.Get(act.PromptID)
		req := chat.PromptResolveRequest{
			SessionID: act.SessionID,
			PromptID:  act.PromptID,
			Decision:  act.Decision,
			Scope:     chat.PromptScope(act.Scope),
			Feedback:  act.Feedback,
		}
		if t.bug == "planted_skip_cascade" && act.Decision == "reject" && strings.TrimSpace(act.Feedback) == "" {
			req.Feedback = "planted-bypass"
		}
		if act.Decision == "approve" && existedBefore && len(beforeSnap.Questions) > 0 {
			switch act.AnswerMode {
			case "valid_deep":
				req.Answers = map[string][]string{"mode": {"deep"}, "extras": {"wal", "fts"}}
				req.CustomAnswers = map[string]string{"depth": "3"}
			case "valid_fast":
				req.Answers = map[string][]string{"mode": {"fast"}}
			case "valid_label_deep":
				req.Answers = map[string][]string{"mode": {"Deep"}}
				req.CustomAnswers = map[string]string{"depth": "3"}
			case "missing_req":
				req.Answers = map[string][]string{"mode": {"deep"}}
			case "inactive_answered":
				req.Answers = map[string][]string{"mode": {"fast"}}
				req.CustomAnswers = map[string]string{"depth": "should-fail"}
			case "bad_option":
				req.Answers = map[string][]string{"mode": {"invalid_opt"}}
			case "multi_on_single":
				req.Answers = map[string][]string{"mode": {"fast", "deep"}}
				req.CustomAnswers = map[string]string{"depth": "3"}
			case "nonstring_form_opt":
				req.FormResponse = map[string]any{"mode": 12345}
			case "empty_slice_form":
				req.FormResponse = map[string]any{"mode": "deep", "depth": []any{""}}
			default:
				req.Answers = map[string][]string{"mode": {"fast"}}
			}
		}

		t.mu.Lock()
		targetSlot := t.waiters[act.PromptID]
		t.mu.Unlock()

		res, _, err := t.reg.Resolve(ctx, req)
		if err != nil {
			errKind := "other"
			switch {
			case errors.Is(err, chat.ErrPromptNotFound):
				errKind = "not_found"
			case errors.Is(err, chat.ErrPromptSettled):
				errKind = "settled"
			case errors.Is(err, chat.ErrInvalidArgument):
				errKind = "invalid_arg"
			}
			return map[string]any{
				"ok":          true,
				"resolved":    false,
				"errKind":     errKind,
				"error":       err.Error(),
				"answerMode":  act.AnswerMode,
				"wasQuestion": existedBefore && len(beforeSnap.Questions) > 0,
				"scope":       act.Scope,
				"decision":    act.Decision,
			}, nil
		}

		if res.RuleID != "" && existedBefore {
			rk := prRuleSpecKey(beforeSnap.ProjectKey, beforeSnap.ToolName, beforeSnap.ActionPattern)
			t.mu.Lock()
			if res.Scope == chat.PromptScopeProject {
				t.approvedRules[rk] = true
				t.projectRules[rk] = res.RuleID
			} else if res.Scope == chat.PromptScopeSession {
				t.sessionRules[beforeSnap.SessionID+"|"+rk] = res.RuleID
			}
			t.mu.Unlock()
		}

		targetOut := t.awaitSlot(targetSlot)
		cascadedOuts := make(map[string]prWaiterOutcome, len(res.CascadedPromptIDs))
		for _, cid := range res.CascadedPromptIDs {
			cascadedOuts[cid] = t.awaitWaiter(cid)
		}
		autoOuts := make(map[string]prWaiterOutcome, len(res.AutoApprovedPromptIDs))
		for _, aid := range res.AutoApprovedPromptIDs {
			autoOuts[aid] = t.awaitWaiter(aid)
		}

		return map[string]any{
			"ok":                  true,
			"resolved":            true,
			"promptId":            res.PromptID,
			"decision":            res.Decision,
			"scope":               string(res.Scope),
			"feedback":            res.Feedback,
			"hasRuleId":           res.RuleID != "",
			"answerMode":          act.AnswerMode,
			"wasQuestion":         existedBefore && len(beforeSnap.Questions) > 0,
			"cascadedIds":         nonNilSlice(slices.Clone(res.CascadedPromptIDs)),
			"autoApprovedIds":     nonNilSlice(slices.Clone(res.AutoApprovedPromptIDs)),
			"targetWaiter":        targetOut,
			"cascadedWaiters":     cascadedOuts,
			"autoApprovedWaiters": autoOuts,
		}, nil

	case "cancel_one":
		settled, err := t.reg.Cancel(act.SessionID, act.PromptID, "manual cancel")
		if err != nil {
			errKind := "other"
			if errors.Is(err, chat.ErrPromptSettled) {
				errKind = "settled"
			} else if errors.Is(err, chat.ErrPromptNotFound) {
				errKind = "not_found"
			}
			return map[string]any{"ok": true, "cancelled": false, "errKind": errKind, "error": err.Error()}, nil
		}
		out := t.awaitWaiter(act.PromptID)
		return map[string]any{
			"ok":        true,
			"cancelled": true,
			"promptId":  settled.PromptID,
			"status":    string(settled.Status),
			"waiter":    out,
		}, nil

	case "cancel_session":
		settled := t.reg.CancelSession(act.SessionID, "session cancel")
		ids := make([]string, 0, len(settled))
		for _, p := range settled {
			ids = append(ids, p.PromptID)
			t.awaitWaiter(p.PromptID)
		}
		slices.Sort(ids)
		return map[string]any{"ok": true, "cancelledIds": ids}, nil

	case "list_cold":
		coldList, err1 := t.svc.ListPrompts(ctx, "s_cold")
		missList, err2 := t.svc.ListPrompts(ctx, "missing-session")
		return map[string]any{
			"ok":           err1 == nil && err2 == nil,
			"coldLen":      len(coldList),
			"coldIsNil":    coldList == nil,
			"missingLen":   len(missList),
			"missingIsNil": missList == nil,
			"adapterOpens": t.adp.OpenCount(),
		}, nil

	case "match_rule_reopen":
		proj := t.projA
		if act.SessionID == "s2" {
			proj = t.projAAlt
		}
		probe := chat.PendingPrompt{
			SessionID:      act.SessionID,
			ProjectKey:     chat.NormalizeProjectKey(proj),
			ToolName:       act.Tool,
			ActionPattern:  act.Pattern,
			CommandPreview: act.Cmd,
			Kind:           chat.PromptKindApproval,
		}
		if act.L3 {
			probe.RiskLevel = "L3"
		}
		_, liveMatched, err1 := t.reg.MatchRule(ctx, act.SessionID, proj, probe)

		reopened := chat.NewPromptRegistry(t.db)
		reopened.SetClock(t.clock.Now)
		_, reopenedMatched, err2 := reopened.MatchRule(ctx, act.SessionID, proj, probe)
		reopenedRules, err3 := reopened.ListProjectRules(ctx, proj)

		return map[string]any{
			"ok":              err1 == nil && err2 == nil && err3 == nil,
			"liveMatched":     liveMatched,
			"reopenedMatched": reopenedMatched,
			"reopenedCount":   len(reopenedRules),
		}, nil

	case "revoke_rule":
		rules, err := t.svc.ListPermissionRules(ctx, t.projA)
		if err != nil {
			return map[string]any{"ok": false, "error": err.Error()}, nil
		}
		targetTool := strings.ToLower(strings.TrimSpace(act.Tool))
		targetPat := strings.TrimSpace(act.Pattern)
		if targetPat == "" {
			targetPat = "*"
		}
		for _, r := range rules {
			if r.ToolName == targetTool && r.ActionPattern == targetPat {
				rerr := t.svc.RevokePermissionRule(ctx, r.ID)
				if rerr != nil {
					if errors.Is(rerr, chat.ErrPermissionRuleNotFound) {
						return map[string]any{"ok": true, "revoked": false, "notFound": true}, nil
					}
					return map[string]any{"ok": false, "error": rerr.Error()}, nil
				}
				rk := prRuleSpecKey(r.ProjectKey, r.ToolName, r.ActionPattern)
				t.mu.Lock()
				delete(t.approvedRules, rk)
				delete(t.projectRules, rk)
				t.mu.Unlock()
				reopened := chat.NewPromptRegistry(t.db)
				probe := chat.PendingPrompt{
					SessionID:      "s2",
					ProjectKey:     chat.NormalizeProjectKey(t.projAAlt),
					ToolName:       act.Tool,
					ActionPattern:  act.Pattern,
					CommandPreview: act.Cmd,
					Kind:           chat.PromptKindApproval,
				}
				matchedRule, matched, _ := reopened.MatchRule(ctx, "s2", t.projAAlt, probe)
				remRules, _ := reopened.ListProjectRules(ctx, t.projAAlt)
				hasOtherMatchingRule := false
				for _, rr := range remRules {
					if rr.ID != r.ID && rr.ToolName == targetTool &&
						(rr.ActionPattern == "*" || rr.ActionPattern == targetPat) {
						hasOtherMatchingRule = true
					}
				}
				stillMatches := (matched && matchedRule.ID == r.ID) || (matched && !hasOtherMatchingRule)
				return map[string]any{
					"ok":           true,
					"revoked":      true,
					"scope":        "project",
					"stillMatches": stillMatches,
				}, nil
			}
		}
		sKey := act.SessionID + "|" + prRuleSpecKey(t.projA, act.Tool, act.Pattern)
		t.mu.Lock()
		sidRule := t.sessionRules[sKey]
		t.mu.Unlock()
		if sidRule != "" {
			if rerr := t.reg.RevokeRule(ctx, sidRule); rerr == nil {
				t.mu.Lock()
				delete(t.sessionRules, sKey)
				t.mu.Unlock()
				probe := chat.PendingPrompt{
					SessionID:      act.SessionID,
					ProjectKey:     chat.NormalizeProjectKey(t.projA),
					ToolName:       act.Tool,
					ActionPattern:  act.Pattern,
					CommandPreview: act.Cmd,
					Kind:           chat.PromptKindApproval,
				}
				matchedRule, matched, _ := t.reg.MatchRule(ctx, act.SessionID, t.projA, probe)
				stillMatches := matched && matchedRule.ID == sidRule
				return map[string]any{
					"ok":           true,
					"revoked":      true,
					"scope":        "session",
					"stillMatches": stillMatches,
				}, nil
			}
		}
		return map[string]any{"ok": true, "revoked": false, "notFound": true}, nil

	case "advance_clock":
		d := time.Duration(act.Minutes) * time.Minute
		if act.Minutes == 10 {
			d = chat.DefaultPromptRetention + time.Second
		}
		nowBefore := t.clock.Advance(d)
		t.mu.Lock()
		settledCopy := make(map[string]time.Time, len(t.settledTimes))
		for id, st := range t.settledTimes {
			settledCopy[id] = st
		}
		t.mu.Unlock()

		expiredStillFound := []string{}
		freshMissing := []string{}
		evictedCount := 0
		retainedCount := 0
		pendingSet := make(map[string]bool)
		for _, p := range t.reg.ListPending("") {
			pendingSet[p.PromptID] = true
		}
		for id, st := range settledCopy {
			if pendingSet[id] {
				continue
			}
			_, found := t.reg.Get(id)
			nowAfter := t.clock.Now()
			if nowBefore.Sub(st) > chat.DefaultPromptRetention {
				if found {
					expiredStillFound = append(expiredStillFound, id)
				} else {
					evictedCount++
				}
			} else if nowAfter.Sub(st) <= chat.DefaultPromptRetention {
				if !found {
					freshMissing = append(freshMissing, id)
				} else {
					retainedCount++
				}
			}
		}
		slices.Sort(expiredStillFound)
		slices.Sort(freshMissing)
		return map[string]any{
			"ok":                true,
			"evictedCount":      evictedCount,
			"retainedCount":     retainedCount,
			"expiredStillFound": expiredStillFound,
			"freshMissing":      freshMissing,
		}, nil

	default:
		return nil, fmt.Errorf("prompt_registry_rules: unknown op %q", act.Op)
	}
}

func (t *promptRegistryTarget) awaitWaiter(promptID string) prWaiterOutcome {
	t.mu.Lock()
	slot := t.waiters[promptID]
	t.mu.Unlock()
	return t.awaitSlot(slot)
}

func (t *promptRegistryTarget) awaitSlot(slot *prWaiterSlot) prWaiterOutcome {
	if slot == nil {
		return prWaiterOutcome{}
	}
	select {
	case <-slot.doneCh:
		t.mu.Lock()
		out := slot.out
		t.mu.Unlock()
		return out
	case <-time.After(500 * time.Millisecond):
		return prWaiterOutcome{Done: false}
	}
}

func (t *promptRegistryTarget) Observe(ctx context.Context) (any, error) {
	pending := t.reg.ListPending("")
	orderingOK := true
	for i := 1; i < len(pending); i++ {
		prev, cur := pending[i-1], pending[i]
		if cur.CreatedAt.Before(prev.CreatedAt) ||
			(cur.CreatedAt.Equal(prev.CreatedAt) && cur.PromptID < prev.PromptID) {
			orderingOK = false
			break
		}
	}
	pendingSummaries := make([]map[string]any, 0, len(pending))
	for _, p := range pending {
		pendingSummaries = append(pendingSummaries, map[string]any{
			"promptId":  p.PromptID,
			"sessionId": p.SessionID,
			"turnId":    p.TurnItemID,
			"kind":      string(p.Kind),
			"tool":      p.ToolName,
			"pattern":   p.ActionPattern,
			"l3":        !p.CanAutoApprove(),
		})
	}

	dbRules, err := t.svc.ListPermissionRules(ctx, "")
	if err != nil {
		return nil, err
	}
	t.mu.Lock()
	phantomRules := []string{}
	dbRuleKeys := make([]string, 0, len(dbRules))
	for _, r := range dbRules {
		rk := prRuleSpecKey(r.ProjectKey, r.ToolName, r.ActionPattern)
		dbRuleKeys = append(dbRuleKeys, rk)
		if !t.approvedRules[rk] {
			phantomRules = append(phantomRules, rk)
		}
	}
	t.mu.Unlock()
	slices.Sort(dbRuleKeys)
	slices.Sort(phantomRules)

	return map[string]any{
		"pending":      pendingSummaries,
		"pendingCount": len(pendingSummaries),
		"orderingOk":   orderingOK,
		"dbRules":      dbRuleKeys,
		"phantomRules": phantomRules,
		"adapterOpens": t.adp.OpenCount(),
	}, nil
}
