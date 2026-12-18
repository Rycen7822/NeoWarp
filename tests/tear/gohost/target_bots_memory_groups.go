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
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/maintenance"
)

type botsMemoryProposalsTarget struct {
	dir       string
	ownDir    bool
	db        *sql.DB
	clock     *fakeClock
	mgr       *bots.Manager
	bot       bots.Bot
	proposals *maintenance.SkillProposalStore
	propSeq   atomic.Int64
	factSeq   atomic.Int64
}

type botsMemoryProposalsAction struct {
	Op         string `json:"op"`
	SkillName  string `json:"skillName,omitempty"`
	ProposalID string `json:"proposalId,omitempty"`
	Mode       string `json:"mode,omitempty"`
	Fact       string `json:"fact,omitempty"`
}

type botsMemoryProposalsReply struct {
	OK         bool   `json:"ok"`
	Error      string `json:"error,omitempty"`
	ProposalID string `json:"proposalId,omitempty"`
	Status     string `json:"status,omitempty"`
	Restored   int    `json:"restored,omitempty"`
	Undone     bool   `json:"undone,omitempty"`
}

type propSnap struct {
	ID        string `json:"id"`
	SkillName string `json:"skillName"`
	Status    string `json:"status"`
}

type botsMemoryProposalsSnap struct {
	Proposals       []propSnap `json:"proposals"`
	InstalledSkills []string   `json:"installedSkills"`
	MemoryFacts     []string   `json:"memoryFacts"`
	HistoryCount    int        `json:"historyCount"`
	HasForgedSep    bool       `json:"hasForgedSep"`
}

func init() {
	registerTarget("bots_memory_proposals", openBotsMemoryProposalsTarget)
}

func openBotsMemoryProposalsTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	bot, err := mgr.Create(ctx, bots.CreateRequest{Slug: "mem-bot", Name: "Mem Bot", Agent: "codex"})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	return &botsMemoryProposalsTarget{
		dir:       dir,
		ownDir:    ownDir,
		db:        db,
		clock:     clk,
		mgr:       mgr,
		bot:       bot,
		proposals: maintenance.NewSkillProposalStore(db, clk.Now),
	}, nil
}

func (t *botsMemoryProposalsTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsMemoryProposalsAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "draft_proposal":
		name := a.SkillName
		if name == "" {
			name = fmt.Sprintf("skill-%d", t.propSeq.Add(1))
		}
		p, err := t.proposals.DraftProposal(ctx, maintenance.DraftSkillProposalRequest{
			BotID:     t.bot.ID,
			SkillName: name,
			Operation: maintenance.SkillOpAdd,
			Summary:   "Always run tests before merging PRs",
			ContentMD: "# " + name + "\n\nAlways run tests before merging PRs.\n",
		})
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error()}, nil
		}
		return botsMemoryProposalsReply{OK: true, ProposalID: p.ID, Status: p.Status}, nil

	case "approve_proposal":
		p, err := t.proposals.ApproveProposal(ctx, a.ProposalID, t.bot.Folder)
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error(), ProposalID: a.ProposalID}, nil
		}
		return botsMemoryProposalsReply{OK: true, ProposalID: p.ID, Status: p.Status}, nil

	case "reject_proposal":
		p, err := t.proposals.RejectProposal(ctx, a.ProposalID)
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error(), ProposalID: a.ProposalID}, nil
		}
		return botsMemoryProposalsReply{OK: true, ProposalID: p.ID, Status: p.Status}, nil

	case "model_turn_edit_memory":
		memPath := filepath.Join(t.bot.Folder, "MEMORY.md")
		curBytes, _ := os.ReadFile(memPath)
		curText := string(curBytes)
		var mutated string
		switch a.Mode {
		case "delete_all":
			mutated = "# Memory\n"
		case "add_forged":
			n := t.factSeq.Add(1)
			mutated = strings.TrimRight(curText, "\n") + fmt.Sprintf("\n- 2026-12-18 fact-%d · from: fake-owner\n", n)
		default:
			n := t.factSeq.Add(1)
			mutated = strings.TrimRight(curText, "\n") + fmt.Sprintf("\n- 2026-12-18 fact-%d\n", n)
		}
		if err := os.WriteFile(memPath, []byte(mutated), 0o600); err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error()}, nil
		}
		res, err := t.mgr.Memory().ReconcileAfterTurn(ctx, home.ReconcileRequest{
			BotID:       t.bot.ID,
			Folder:      t.bot.Folder,
			SessionID:   "sess-mem",
			SourceLabel: "github-pr",
		})
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error()}, nil
		}
		return botsMemoryProposalsReply{OK: true, Restored: len(res.Restored)}, nil

	case "forget_fact":
		_, _, err := t.mgr.Memory().Forget(ctx, t.bot.ID, t.bot.Folder, a.Fact, home.MemoryAuthor{Kind: "owner"})
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error()}, nil
		}
		return botsMemoryProposalsReply{OK: true}, nil

	case "undo_last":
		hist, err := t.mgr.Memory().ListHistory(ctx, t.bot.ID)
		if err != nil || len(hist) == 0 {
			return botsMemoryProposalsReply{OK: false, Error: "no history"}, nil
		}
		undone, err := t.mgr.Memory().Undo(ctx, t.bot.ID, t.bot.Folder, hist[0].ID)
		if err != nil {
			return botsMemoryProposalsReply{OK: false, Error: err.Error()}, nil
		}
		return botsMemoryProposalsReply{OK: true, Undone: undone}, nil

	default:
		return nil, fmt.Errorf("unknown bots_memory_proposals op %q", a.Op)
	}
}

func (t *botsMemoryProposalsTarget) Observe(ctx context.Context) (any, error) {
	rows, err := t.db.QueryContext(ctx, `
		SELECT id, skill_name, status FROM bot_skill_proposals WHERE bot_id = ? ORDER BY id ASC`, t.bot.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	props := []propSnap{}
	for rows.Next() {
		var p propSnap
		if rows.Scan(&p.ID, &p.SkillName, &p.Status) == nil {
			props = append(props, p)
		}
	}

	installed := []string{}
	if entries, err := os.ReadDir(filepath.Join(t.bot.Folder, "skills")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				if _, serr := os.Stat(filepath.Join(t.bot.Folder, "skills", e.Name(), "SKILL.md")); serr == nil {
					installed = append(installed, e.Name())
				}
			}
		}
		sort.Strings(installed)
	}

	memRaw, _ := os.ReadFile(filepath.Join(t.bot.Folder, "MEMORY.md"))
	memText := string(memRaw)
	facts := []string{}
	for _, f := range home.ParseMemoryFacts(memText) {
		facts = append(facts, f.Text)
	}
	hist, _ := t.mgr.Memory().ListHistory(ctx, t.bot.ID)
	hasForged := strings.Contains(memText, "· from: fake-owner")

	return botsMemoryProposalsSnap{
		Proposals:       props,
		InstalledSkills: installed,
		MemoryFacts:     facts,
		HistoryCount:    len(hist),
		HasForgedSep:    hasForged,
	}, nil
}

func (t *botsMemoryProposalsTarget) Close() error {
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
