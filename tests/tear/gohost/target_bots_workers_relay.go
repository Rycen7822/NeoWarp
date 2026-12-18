package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/control"
	"github.com/Rycen7822/NeoWarp/internal/bots/relay"
)

type botsWorkersRelayTarget struct {
	dir        string
	ownDir     bool
	db         *sql.DB
	clock      *fakeClock
	botID      string
	orch       *control.Orchestrator
	upstream   *httptest.Server
	relaySrv   *relay.BotToolRelay
	httpClient *http.Client
	mu         sync.Mutex
	tokens     map[string]string
	revokedTok map[string]string
	dispToA    map[string]string
	aToDisp    map[string]string
	dispSeq    int
}

type botsWorkersRelayAction struct {
	Op          string `json:"op"`
	ReqID       string `json:"reqId,omitempty"`
	Spec        string `json:"spec,omitempty"`
	KeepOpen    bool   `json:"keepOpen,omitempty"`
	DispatchID  string `json:"dispatchId,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Owner       string `json:"owner,omitempty"`
	UseStaleGen bool   `json:"useStaleGen,omitempty"`
	WithOrigin  bool   `json:"withOrigin,omitempty"`
	UseRevoked  bool   `json:"useRevoked,omitempty"`
}

type botsWorkersRelayReply struct {
	OK          bool     `json:"ok"`
	Error       string   `json:"error,omitempty"`
	DispatchID  string   `json:"dispatchId,omitempty"`
	State       string   `json:"state,omitempty"`
	ReleasedIDs []string `json:"releasedIds,omitempty"`
	StatusCode  int      `json:"statusCode,omitempty"`
	HasToken    bool     `json:"hasToken,omitempty"`
}

type workerSnap struct {
	DispatchID string `json:"dispatchId"`
	State      string `json:"state"`
	KeepOpen   bool   `json:"keepOpen"`
	Released   bool   `json:"released"`
}

type botsWorkersRelaySnap struct {
	Workers        []workerSnap      `json:"workers"`
	RelayListening bool              `json:"relayListening"`
	ActiveOwners   []string          `json:"activeOwners"`
	RevokedOwners  []string          `json:"revokedOwners"`
	BotRevGen      map[string]uint64 `json:"botRevGen"`
}

func init() {
	registerTarget("bots_workers_relay", openBotsWorkersRelayTarget)
}

func openBotsWorkersRelayTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	bot, err := mgr.Create(ctx, bots.CreateRequest{
		Slug:  "alpha",
		Name:  "Alpha",
		Agent: "codex",
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	orch := control.NewOrchestrator(db, clk.Now)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"jsonrpc":"2.0","id":1,"result":{"ok":true}}`)
	}))
	rly := relay.NewBotToolRelay(relay.RelayConfig{
		Resolver: func(_ context.Context, _ relay.CredentialLookupRequest) relay.CredentialAnswer {
			return relay.CredentialAnswer{
				Kind:    relay.AnswerReady,
				URL:     upstream.URL,
				Headers: map[string]string{"Authorization": "Bearer secret-upstream-token"},
			}
		},
	})
	return &botsWorkersRelayTarget{
		dir:        dir,
		ownDir:     ownDir,
		db:         db,
		clock:      clk,
		botID:      bot.ID,
		orch:       orch,
		upstream:   upstream,
		relaySrv:   rly,
		httpClient: &http.Client{Timeout: 3 * time.Second},
		tokens:     make(map[string]string),
		revokedTok: make(map[string]string),
		dispToA:    make(map[string]string),
		aToDisp:    make(map[string]string),
	}, nil
}

func (t *botsWorkersRelayTarget) aliasDispatch(realID string) string {
	if realID == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.dispToA[realID]; ok {
		return a
	}
	t.dispSeq++
	a := fmt.Sprintf("w-%d", t.dispSeq)
	t.dispToA[realID] = a
	t.aToDisp[a] = realID
	return a
}

func (t *botsWorkersRelayTarget) resolveDispatch(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if realID, ok := t.aToDisp[alias]; ok {
		return realID
	}
	return alias
}

func (t *botsWorkersRelayTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsWorkersRelayAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "worker_start":
		spec := a.Spec
		if spec == "" {
			spec = "implement feature"
		}
		d, err := t.orch.WorkerStart(ctx, control.WorkerStartRequest{
			BotID:             t.botID,
			Agent:             "codex",
			Spec:              spec,
			KeepOpen:          a.KeepOpen,
			CallerFingerprint: "tear-caller",
			RequestID:         a.ReqID,
		})
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error()}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(d.DispatchID), State: string(d.State)}, nil

	case "worker_done":
		outcome := a.Outcome
		if outcome == "" {
			outcome = "succeeded"
		}
		s, err := t.orch.SettleWorkerDone(ctx, control.WorkerDoneRequest{
			DispatchID:     t.resolveDispatch(a.DispatchID),
			Outcome:        outcome,
			Body:           "completed work",
			ArchiveContent: "archived log output",
		})
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error(), DispatchID: a.DispatchID}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(s.Dispatch.DispatchID), State: string(s.Dispatch.State)}, nil

	case "worker_stop":
		d, err := t.orch.WorkerStop(ctx, t.resolveDispatch(a.DispatchID), "", "")
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error(), DispatchID: a.DispatchID}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(d.DispatchID), State: string(d.State)}, nil

	case "worker_abandon":
		d, err := t.orch.WorkerAbandon(ctx, t.resolveDispatch(a.DispatchID), "", "")
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error(), DispatchID: a.DispatchID}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(d.DispatchID), State: string(d.State)}, nil

	case "worker_keep_open":
		d, err := t.orch.WorkerKeepOpen(ctx, t.resolveDispatch(a.DispatchID), "", "")
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error(), DispatchID: a.DispatchID}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(d.DispatchID), State: string(d.State)}, nil

	case "worker_release":
		res, err := t.orch.WorkerRelease(ctx, t.resolveDispatch(a.DispatchID), "", "")
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error(), DispatchID: a.DispatchID}, nil
		}
		return botsWorkersRelayReply{OK: true, DispatchID: t.aliasDispatch(res.DispatchID), State: res.Status}, nil

	case "advance_and_autorelease":
		t.clock.Advance(3 * time.Minute)
		ids, err := t.orch.ProcessDueAutoReleases(ctx, t.clock.Now())
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error()}, nil
		}
		aliased := make([]string, 0, len(ids))
		for _, id := range ids {
			aliased = append(aliased, t.aliasDispatch(id))
		}
		sort.Strings(aliased)
		return botsWorkersRelayReply{OK: true, ReleasedIDs: aliased}, nil

	case "relay_grant":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		var opts relay.GrantOptions
		if a.UseStaleGen {
			stale := uint64(0)
			if cur := t.relaySrv.BotRevocationGeneration(owner); cur > 0 {
				stale = cur - 1
			} else {
				stale = 999
			}
			opts.ExpectedBotRevocationGen = &stale
		}
		res, err := t.relaySrv.Grant(owner, relay.RelayFolders{Bot: t.dir}, opts)
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error()}, nil
		}
		t.mu.Lock()
		t.tokens[owner] = res.Token
		t.mu.Unlock()
		return botsWorkersRelayReply{OK: true, HasToken: res.Token != ""}, nil

	case "relay_revoke":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		t.mu.Lock()
		if tok := t.tokens[owner]; tok != "" {
			t.revokedTok[owner] = tok
			delete(t.tokens, owner)
		}
		t.mu.Unlock()
		t.relaySrv.Revoke(owner)
		return botsWorkersRelayReply{OK: true}, nil

	case "relay_call":
		owner := a.Owner
		if owner == "" {
			owner = "bot-a"
		}
		origin := t.relaySrv.Origin()
		if origin == "" {
			return botsWorkersRelayReply{OK: false, Error: "relay not listening"}, nil
		}
		t.mu.Lock()
		tok := t.tokens[owner]
		if a.UseRevoked {
			tok = t.revokedTok[owner]
		}
		t.mu.Unlock()
		if tok == "" {
			return botsWorkersRelayReply{OK: false, Error: "no token"}, nil
		}
		url := relay.RelayToolURL(origin, relay.ScopeBot, "cred12345678", false)
		hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error()}, nil
		}
		hreq.Header.Set("Authorization", "Bearer "+tok)
		hreq.Header.Set("Content-Type", "application/json")
		if a.WithOrigin {
			hreq.Header.Set("Origin", "https://evil.example")
		}
		hresp, err := t.httpClient.Do(hreq)
		if err != nil {
			return botsWorkersRelayReply{OK: false, Error: err.Error()}, nil
		}
		_, _ = io.Copy(io.Discard, hresp.Body)
		_ = hresp.Body.Close()
		return botsWorkersRelayReply{OK: true, StatusCode: hresp.StatusCode}, nil

	default:
		return nil, fmt.Errorf("unknown bots_workers_relay op %q", a.Op)
	}
}

func (t *botsWorkersRelayTarget) Observe(ctx context.Context) (any, error) {
	list, err := t.orch.WorkerList(ctx, control.WorkerListFilter{BotID: t.botID})
	if err != nil {
		return nil, err
	}
	workers := make([]workerSnap, 0, len(list))
	for _, w := range list {
		released, _ := w.StartOptions["released"].(bool)
		workers = append(workers, workerSnap{
			DispatchID: t.aliasDispatch(w.DispatchID),
			State:      string(w.State),
			KeepOpen:   w.KeepOpen,
			Released:   released,
		})
	}
	sort.Slice(workers, func(i, j int) bool { return workers[i].DispatchID < workers[j].DispatchID })

	t.mu.Lock()
	activeOwners := make([]string, 0, len(t.tokens))
	for k := range t.tokens {
		activeOwners = append(activeOwners, k)
	}
	revokedOwners := make([]string, 0, len(t.revokedTok))
	for k := range t.revokedTok {
		revokedOwners = append(revokedOwners, k)
	}
	t.mu.Unlock()
	sort.Strings(activeOwners)
	sort.Strings(revokedOwners)

	return botsWorkersRelaySnap{
		Workers:        workers,
		RelayListening: t.relaySrv.Listening(),
		ActiveOwners:   activeOwners,
		RevokedOwners:  revokedOwners,
		BotRevGen: map[string]uint64{
			"bot-a": t.relaySrv.BotRevocationGeneration("bot-a"),
			"bot-b": t.relaySrv.BotRevocationGeneration("bot-b"),
		},
	}, nil
}

func (t *botsWorkersRelayTarget) Close() error {
	if t.relaySrv != nil {
		_ = t.relaySrv.Close()
		t.relaySrv = nil
	}
	if t.upstream != nil {
		t.upstream.Close()
		t.upstream = nil
	}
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
