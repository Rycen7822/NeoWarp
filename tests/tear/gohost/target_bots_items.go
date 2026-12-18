package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"

	"github.com/Rycen7822/NeoWarp/internal/bots"
	"github.com/Rycen7822/NeoWarp/internal/bots/home"
	"github.com/Rycen7822/NeoWarp/internal/bots/items"
)

type botsItemsTarget struct {
	dir     string
	ownDir  bool
	db      *sql.DB
	clock   *fakeClock
	mgr     *bots.Manager
	items   *items.Store
	itemSeq atomic.Int64
	mu      sync.Mutex
	botToA  map[string]string
	itemToA map[string]string
	aToItem map[string]string
	botSeq  int
	uidSeq  int
}

type botsItemsAction struct {
	Op          string `json:"op"`
	Slug        string `json:"slug,omitempty"`
	Agent       string `json:"agent,omitempty"`
	TemplateID  string `json:"templateId,omitempty"`
	RemoveFiles bool   `json:"removeFiles,omitempty"`
	Status      string `json:"status,omitempty"`
	Actor       string `json:"actor,omitempty"`
	StaleVer    bool   `json:"staleVer,omitempty"`
	ItemUID     string `json:"itemUid,omitempty"`
	Paused      bool   `json:"paused,omitempty"`
}

type botsItemsReply struct {
	OK      bool   `json:"ok"`
	Error   string `json:"error,omitempty"`
	BotID   string `json:"botId,omitempty"`
	ItemUID string `json:"itemUid,omitempty"`
	Number  int    `json:"number,omitempty"`
	Version int64  `json:"version,omitempty"`
	Status  string `json:"status,omitempty"`
}

type itemSnap struct {
	UID             string `json:"uid"`
	BotID           string `json:"botId"`
	Number          int    `json:"number"`
	Version         int64  `json:"version"`
	Status          string `json:"status"`
	CanceledByOwner bool   `json:"canceledByOwner"`
}

type botSnap struct {
	ID           string `json:"id"`
	Slug         string `json:"slug"`
	Paused       bool   `json:"paused"`
	FolderExists bool   `json:"folderExists"`
	OwnsHome     bool   `json:"ownsHome"`
}

type botsItemsSnap struct {
	Bots      []botSnap  `json:"bots"`
	Items     []itemSnap `json:"items"`
	OwedCount int        `json:"owedCount"`
	DiskDirs  []string   `json:"diskDirs"`
}

func init() {
	registerTarget("bots_items", openBotsItemsTarget)
}

func openBotsItemsTarget(_ context.Context, req openRequest) (targetInstance, error) {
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
	st := items.NewStore(db, clk.Now)
	return &botsItemsTarget{
		dir:     dir,
		ownDir:  ownDir,
		db:      db,
		clock:   clk,
		mgr:     mgr,
		items:   st,
		botToA:  make(map[string]string),
		itemToA: make(map[string]string),
		aToItem: make(map[string]string),
	}, nil
}

func (t *botsItemsTarget) aliasBot(realID string) string {
	if realID == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.botToA[realID]; ok {
		return a
	}
	t.botSeq++
	a := fmt.Sprintf("b-%d", t.botSeq)
	t.botToA[realID] = a
	return a
}

func (t *botsItemsTarget) aliasItem(realUID string) string {
	if realUID == "" {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.itemToA[realUID]; ok {
		return a
	}
	t.uidSeq++
	a := fmt.Sprintf("i-%d", t.uidSeq)
	t.itemToA[realUID] = a
	t.aToItem[a] = realUID
	return a
}

func (t *botsItemsTarget) resolveItem(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if realUID, ok := t.aToItem[alias]; ok {
		return realUID
	}
	return alias
}

func (t *botsItemsTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a botsItemsAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "create_bot":
		ag := a.Agent
		if ag == "" {
			ag = "codex"
		}
		bot, err := t.mgr.Create(ctx, bots.CreateRequest{
			Slug:       a.Slug,
			Name:       "Bot " + a.Slug,
			Agent:      ag,
			TemplateID: a.TemplateID,
		})
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		return botsItemsReply{OK: true, BotID: t.aliasBot(bot.ID)}, nil

	case "update_bot":
		p := a.Paused
		bot, err := t.mgr.Update(ctx, a.Slug, bots.UpdateRequest{Paused: &p})
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		return botsItemsReply{OK: true, BotID: t.aliasBot(bot.ID)}, nil

	case "delete_bot":
		if err := t.mgr.Delete(ctx, a.Slug, a.RemoveFiles); err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		return botsItemsReply{OK: true}, nil

	case "add_item":
		bot, err := t.mgr.Get(ctx, a.Slug)
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		n := t.itemSeq.Add(1)
		it, err := t.items.Add(ctx, items.AddRequest{
			BotID:     bot.ID,
			Title:     fmt.Sprintf("Task %d", n),
			Status:    a.Status,
			Actor:     items.Actor{Kind: "bot", ID: bot.ID},
			QueueMail: true,
		})
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		return botsItemsReply{
			OK:      true,
			BotID:   t.aliasBot(bot.ID),
			ItemUID: t.aliasItem(it.UID),
			Number:  it.Number,
			Version: it.Version,
			Status:  string(it.Status),
		}, nil

	case "set_item_status":
		cur, err := t.items.Get(ctx, t.resolveItem(a.ItemUID))
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error()}, nil
		}
		expVer := cur.Version
		if a.StaleVer && expVer > 1 {
			expVer--
		} else if a.StaleVer {
			expVer = 999
		}
		st := a.Status
		actorKind := a.Actor
		if actorKind == "" {
			actorKind = "bot"
		}
		note := ""
		reason := ""
		if st == "waiting" {
			note = "waiting on CI"
		}
		if st == "canceled" {
			reason = "no longer needed"
		}
		updated, err := t.items.Set(ctx, items.SetRequest{
			ItemUID:         cur.UID,
			ExpectedVersion: expVer,
			Status:          &st,
			Note:            note,
			Reason:          reason,
			Actor:           items.Actor{Kind: actorKind, ID: actorKind + "-1"},
			QueueMail:       true,
		})
		if err != nil {
			return botsItemsReply{OK: false, Error: err.Error(), ItemUID: t.aliasItem(cur.UID)}, nil
		}
		return botsItemsReply{
			OK:      true,
			ItemUID: t.aliasItem(updated.UID),
			Number:  updated.Number,
			Version: updated.Version,
			Status:  string(updated.Status),
		}, nil

	default:
		return nil, fmt.Errorf("unknown bots_items op %q", a.Op)
	}
}

func (t *botsItemsTarget) Observe(ctx context.Context) (any, error) {
	list, err := t.mgr.List(ctx)
	if err != nil {
		return nil, err
	}
	botSnaps := make([]botSnap, 0, len(list))
	for _, b := range list {
		_, statErr := os.Stat(b.Folder)
		ownErr := home.AssertBotOwnsHome(b.Folder, b.ID)
		botSnaps = append(botSnaps, botSnap{
			ID:           t.aliasBot(b.ID),
			Slug:         b.Slug,
			Paused:       b.Paused,
			FolderExists: statErr == nil,
			OwnsHome:     ownErr == nil,
		})
	}
	sort.Slice(botSnaps, func(i, j int) bool { return botSnaps[i].Slug < botSnaps[j].Slug })

	allItems, err := t.items.List(ctx, items.ListFilter{IncludeClosed: true, Limit: 100})
	if err != nil {
		return nil, err
	}
	itemSnaps := make([]itemSnap, 0, len(allItems))
	for _, it := range allItems {
		itemSnaps = append(itemSnaps, itemSnap{
			UID:             t.aliasItem(it.UID),
			BotID:           t.aliasBot(it.BotID),
			Number:          it.Number,
			Version:         it.Version,
			Status:          string(it.Status),
			CanceledByOwner: it.CanceledByOwner,
		})
	}
	sort.Slice(itemSnaps, func(i, j int) bool { return itemSnaps[i].Number < itemSnaps[j].Number })

	var owedCount int
	_ = t.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM bot_item_events WHERE mail_state = 'owed'`).Scan(&owedCount)

	diskDirs := []string{}
	if entries, err := os.ReadDir(filepath.Join(t.dir, "bots")); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				diskDirs = append(diskDirs, e.Name())
			}
		}
		sort.Strings(diskDirs)
	}
	return botsItemsSnap{
		Bots:      botSnaps,
		Items:     itemSnaps,
		OwedCount: owedCount,
		DiskDirs:  diskDirs,
	}, nil
}

func (t *botsItemsTarget) Close() error {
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
