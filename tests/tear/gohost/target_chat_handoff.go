package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/delivery"
	"github.com/Rycen7822/NeoWarp/internal/chat/handoff"
	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
)

type chatHandoffTarget struct {
	dir     string
	ownDir  bool
	db      *sql.DB
	clock   *fakeClock
	journal *journal.Store
	leases  *handoff.LeaseStore
	cpSvc   *checkpoints.Service
	rewind  *checkpoints.RewindOrchestrator
	sessID  string
	opSeq   atomic.Int64
	itemSeq atomic.Int64
}

type chatHandoffAction struct {
	Op              string `json:"op"`
	ExpectedFence   int64  `json:"expectedFence,omitempty"`
	Fence           int64  `json:"fence,omitempty"`
	DeathProven     bool   `json:"deathProven,omitempty"`
	ProviderOutcome string `json:"providerOutcome,omitempty"`
	RestoreFiles    bool   `json:"restoreFiles,omitempty"`
	TargetAgent     string `json:"targetAgent,omitempty"`
	Perm            string `json:"perm,omitempty"`
}

type chatHandoffReply struct {
	OK            bool   `json:"ok"`
	Error         string `json:"error,omitempty"`
	Fence         int64  `json:"fence,omitempty"`
	Phase         string `json:"phase,omitempty"`
	FilesRestored bool   `json:"filesRestored,omitempty"`
	EffectiveMode string `json:"effectiveMode,omitempty"`
	NewEpoch      string `json:"newEpoch,omitempty"`
}

type chatHandoffSnap struct {
	ClaimStatus       string `json:"claimStatus"`
	RuntimeFence      int64  `json:"runtimeFence"`
	OwnerPID          int    `json:"ownerPid"`
	PossiblyWriting   bool   `json:"possiblyWriting"`
	Verdict           string `json:"verdict"`
	Epoch             string `json:"epoch"`
	ProviderKind      string `json:"providerKind"`
	PermMode          string `json:"permMode"`
	LatestRewindPhase string `json:"latestRewindPhase"`
	ItemCount         int    `json:"itemCount"`
}

func init() {
	registerTarget("chat_handoff", openChatHandoffTarget)
}

func openChatHandoffTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	js, err := journal.NewStore(journal.StoreOptions{Writer: db, Reader: db, Now: clk.Now})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	leases, err := handoff.NewLeaseStore(db, clk.Now, 30*time.Second)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	cpSvc, err := checkpoints.NewService(checkpoints.ServiceOptions{DB: db, Now: clk.Now})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	rw, err := checkpoints.NewRewindOrchestrator(db, cpSvc, clk.Now)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	sessID := "hsess-1"
	if err := js.CreateSession(ctx, journal.Session{
		ID:           sessID,
		WorkspaceDir: dir,
		ProviderKind: "codex",
		Title:        "Handoff Chat",
	}, "epoch-1"); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := js.UpsertItem(ctx, journal.Item{
		SessionID:      sessID,
		Epoch:          "epoch-1",
		ItemID:         "item-1",
		Ordinal:        1,
		Revision:       1,
		Sequence:       1,
		Kind:           journal.ItemKindMessage,
		Role:           "user",
		LifecycleState: "completed",
		PayloadJSON:    `{"text":"seed"}`,
	}); err != nil {
		_ = db.Close()
		return nil, err
	}
	t := &chatHandoffTarget{
		dir:     dir,
		ownDir:  ownDir,
		db:      db,
		clock:   clk,
		journal: js,
		leases:  leases,
		cpSvc:   cpSvc,
		rewind:  rw,
		sessID:  sessID,
	}
	t.itemSeq.Store(1)
	return t, nil
}

func (t *chatHandoffTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a chatHandoffAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "reserve_owner":
		res, err := t.leases.ReserveOwner(ctx, handoff.ReserveRequest{
			SessionID:     t.sessID,
			ExpectedFence: a.ExpectedFence,
			DeathProven:   a.DeathProven,
		})
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true, Fence: res.Fence}, nil

	case "prove_owner":
		_, err := t.leases.ProveOwner(ctx, t.sessID, a.Fence, 4242, 1000, "prov-1")
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true, Fence: a.Fence}, nil

	case "renew_lease":
		_, err := t.leases.RenewLease(ctx, t.sessID, a.Fence)
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true, Fence: a.Fence}, nil

	case "release_owner":
		err := t.leases.ReleaseOwner(ctx, t.sessID, a.Fence, a.DeathProven)
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true, Fence: a.Fence}, nil

	case "advance_clock":
		t.clock.Advance(60 * time.Second)
		return chatHandoffReply{OK: true}, nil

	case "append_item":
		st, err := t.journal.GetState(ctx, t.sessID)
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		n := t.itemSeq.Add(1)
		err = t.journal.UpsertItem(ctx, journal.Item{
			SessionID:      t.sessID,
			Epoch:          st.Epoch,
			ItemID:         fmt.Sprintf("item-%d", n),
			Ordinal:        n,
			Revision:       1,
			Sequence:       st.LastSequence + 1,
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "completed",
			PayloadJSON:    fmt.Sprintf(`{"text":"msg-%d"}`, n),
		})
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true}, nil

	case "execute_rewind":
		st, err := t.journal.GetState(ctx, t.sessID)
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		opID := fmt.Sprintf("rew-%d", t.opSeq.Add(1))
		res, err := t.rewind.ExecuteRewind(ctx, checkpoints.RewindRequest{
			OperationID:   opID,
			CallerKey:     "tear",
			SessionID:     t.sessID,
			ItemID:        "item-1",
			ExpectedEpoch: st.Epoch,
			RestoreFiles:  a.RestoreFiles,
		}, checkpoints.RewindHooks{
			RevertProvider: func(context.Context, checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				return outcomeFromString(a.ProviderOutcome), nil
			},
		})
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error(), Phase: string(res.Phase)}, nil
		}
		return chatHandoffReply{
			OK:            true,
			Phase:         string(res.Phase),
			FilesRestored: res.FilesRestored,
		}, nil

	case "recover_rewind":
		res, found, err := t.rewind.RecoverRewind(ctx, t.sessID, checkpoints.RewindHooks{
			RecoverProvider: func(context.Context, checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				return outcomeFromString(a.ProviderOutcome), nil
			},
		})
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error(), Phase: string(res.Phase)}, nil
		}
		if !found {
			return chatHandoffReply{OK: true, Phase: "none"}, nil
		}
		return chatHandoffReply{
			OK:            true,
			Phase:         string(res.Phase),
			FilesRestored: res.FilesRestored,
		}, nil

	case "switch_harness":
		sw, err := handoff.PrepareHarnessSwitch(ctx, t.db, t.clock.Now, handoff.HarnessSwitchRequest{
			SessionID:              t.sessID,
			TargetProvider:         a.TargetAgent,
			RequestedPermission:    delivery.PermissionMode(a.Perm),
			TargetSupportsApproval: a.TargetAgent != "pi",
		})
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true, EffectiveMode: string(sw.EffectiveMode)}, nil

	case "commit_harness":
		err := handoff.CommitHarnessSwitch(ctx, t.db, t.clock.Now, t.sessID, "prov-next")
		if err != nil {
			return chatHandoffReply{OK: false, Error: err.Error()}, nil
		}
		return chatHandoffReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown chat_handoff op %q", a.Op)
	}
}

func outcomeFromString(s string) checkpoints.RewindProviderOutcome {
	switch s {
	case "unknown":
		return checkpoints.RewindProviderOutcome{OK: false, OutcomeUnknown: true}
	case "refused":
		return checkpoints.RewindProviderOutcome{OK: false, RefusalReason: "provider-refused"}
	default:
		return checkpoints.RewindProviderOutcome{OK: true}
	}
}

func (t *chatHandoffTarget) Observe(ctx context.Context) (any, error) {
	obs, err := t.leases.Observe(ctx, t.sessID)
	if err != nil {
		return nil, err
	}
	sess, err := t.journal.GetSession(ctx, t.sessID)
	if err != nil {
		return nil, err
	}
	var epoch, permMode string
	_ = t.db.QueryRowContext(ctx, `SELECT epoch, permission_mode FROM chat_state WHERE session_id = ?`, t.sessID).Scan(&epoch, &permMode)
	var itemCount int
	_ = t.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_items WHERE session_id = ? AND epoch = ?`, t.sessID, epoch).Scan(&itemCount)
	phase := ""
	if rec, found, err := t.rewind.LatestPendingRewind(ctx, t.sessID); err == nil && found {
		phase = string(rec.Phase)
	}
	return chatHandoffSnap{
		ClaimStatus:       obs.ClaimStatus,
		RuntimeFence:      obs.RuntimeFence,
		OwnerPID:          obs.OwnerPID,
		PossiblyWriting:   handoff.PossiblyWriting(obs),
		Verdict:           string(obs.Verdict()),
		Epoch:             epoch,
		ProviderKind:      sess.ProviderKind,
		PermMode:          permMode,
		LatestRewindPhase: phase,
		ItemCount:         itemCount,
	}, nil
}

func (t *chatHandoffTarget) Close() error {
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
