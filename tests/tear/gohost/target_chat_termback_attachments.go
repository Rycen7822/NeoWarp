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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/chat/attachments"
	"github.com/Rycen7822/NeoWarp/internal/chat/checkpoints"
	"github.com/Rycen7822/NeoWarp/internal/chat/journal"
	"github.com/Rycen7822/NeoWarp/internal/chat/termback"
	"github.com/Rycen7822/NeoWarp/internal/procutil"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

func init() {
	registerTarget("chat_attachments", openAttachmentsTarget)
	registerTarget("chat_termback", openTermbackTarget)
	registerTarget("chat_journal_pagination", openJournalPaginationTarget)
}

type attachmentsTarget struct {
	dir         string
	ownDir      bool
	bug         string
	db          *sql.DB
	clock       *fakeClock
	journal     *journal.Store
	store       *attachments.Store
	pasteRoot   string
	outsideDir  string
	juncRoot    string
	juncInside  string
	juncReady   bool
	mu          sync.Mutex
	nextAlias   int
	aliasToReal map[string]string
	realToAlias map[string]string
	aliasPath   map[string]string
	aliasOwner  map[string]string
	aliasState  map[string]string
}

type attachmentsAction struct {
	Op        string `json:"op"`
	Caller    string `json:"caller,omitempty"`
	Session   string `json:"session,omitempty"`
	Name      string `json:"name,omitempty"`
	Payload   string `json:"payload,omitempty"`
	Alias     string `json:"alias,omitempty"`
	BadOffset bool   `json:"badOffset,omitempty"`
	Oversize  bool   `json:"oversize,omitempty"`
	Hours     int    `json:"hours,omitempty"`
	PasteKind string `json:"pasteKind,omitempty"`
	RawID     string `json:"rawId,omitempty"`
}

type attachmentsReply struct {
	OK             bool   `json:"ok"`
	Error          string `json:"error,omitempty"`
	Alias          string `json:"alias,omitempty"`
	SanitizedName  string `json:"sanitizedName,omitempty"`
	PathExists     bool   `json:"pathExists"`
	Kept           bool   `json:"kept"`
	ValidUTF8      bool   `json:"validUtf8"`
	WithinRoot     bool   `json:"withinRoot"`
	JunctionTested bool   `json:"junctionTested"`
}

type attachmentsSnap struct {
	InFlightAliases  []string            `json:"inFlightAliases"`
	ReadyAliases     []string            `json:"readyAliases"`
	CommittedAliases []string            `json:"committedAliases"`
	ExistingOnDisk   []string            `json:"existingOnDisk"`
	ClaimsByAlias    map[string][]string `json:"claimsByAlias"`
	SweepingAliases  []string            `json:"sweepingAliases"`
	ActiveSessions   []string            `json:"activeSessions"`
	OutsideIntact    bool                `json:"outsideIntact"`
}

func openAttachmentsTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	clk := newFakeClockAt(time.Now().UTC())
	js, err := journal.NewStore(journal.StoreOptions{Writer: db, Reader: db, Now: clk.Now})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	for _, sid := range []string{"s1", "s2"} {
		if err := js.CreateSession(ctx, journal.Session{
			ID:           sid,
			WorkspaceDir: dir,
			ProviderKind: "codex",
			Title:        "Att " + sid,
		}, "ep-1"); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	st, err := attachments.NewStore(attachments.StoreOptions{
		RootDir:       filepath.Join(dir, "uploads"),
		DB:            db,
		Now:           clk.Now,
		MaxConcurrent: 3,
	})
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	pasteRoot := filepath.Join(dir, "pastes")
	outsideDir := filepath.Join(dir, "outside")
	_ = os.MkdirAll(pasteRoot, 0o755)
	_ = os.MkdirAll(outsideDir, 0o755)
	_ = os.WriteFile(filepath.Join(pasteRoot, "ok.png"), []byte("png"), 0o600)
	_ = os.WriteFile(filepath.Join(outsideDir, "secret.txt"), []byte("top-secret"), 0o600)

	t := &attachmentsTarget{
		dir:         dir,
		ownDir:      ownDir,
		bug:         req.Bug,
		db:          db,
		clock:       clk,
		journal:     js,
		store:       st,
		pasteRoot:   pasteRoot,
		outsideDir:  outsideDir,
		juncRoot:    filepath.Join(dir, "paste-junction"),
		juncInside:  filepath.Join(pasteRoot, "escape-junction"),
		aliasToReal: make(map[string]string),
		realToAlias: make(map[string]string),
		aliasPath:   make(map[string]string),
		aliasOwner:  make(map[string]string),
		aliasState:  make(map[string]string),
	}
	if runtime.GOOS == "windows" {
		if createDirJunction(t.juncRoot, outsideDir) == nil && createDirJunction(t.juncInside, outsideDir) == nil {
			t.juncReady = true
		}
	}
	return t, nil
}

func createDirJunction(linkPath, targetDir string) error {
	cmd := exec.Command("cmd.exe", "/d", "/c", "mklink", "/J", linkPath, targetDir)
	procutil.HideWindow(cmd)
	return cmd.Run()
}

func (t *attachmentsTarget) registerRealID(realID, caller string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if a, ok := t.realToAlias[realID]; ok {
		return a
	}
	t.nextAlias++
	a := fmt.Sprintf("u%d", t.nextAlias)
	t.aliasToReal[a] = realID
	t.realToAlias[realID] = a
	t.aliasOwner[a] = caller
	return a
}

func (t *attachmentsTarget) lookupRealID(alias string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.aliasToReal[alias]
}

func attPayloadBytes(kind string) []byte {
	switch kind {
	case "alpha":
		return []byte("alpha-payload-bytes")
	case "beta":
		return []byte("beta-payload-bytes")
	case "empty":
		return []byte{}
	default:
		return []byte("default-payload")
	}
}

func (t *attachmentsTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a attachmentsAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	caller := a.Caller
	if caller == "" {
		caller = "c1"
	}
	switch a.Op {
	case "start_upload":
		data := attPayloadBytes(a.Payload)
		realID, err := t.store.StartUpload(caller, a.Name, int64(len(data)))
		if err != nil {
			return attachmentsReply{OK: false, Error: err.Error()}, nil
		}
		alias := t.registerRealID(realID, caller)
		t.mu.Lock()
		t.aliasState[alias] = "inflight"
		t.mu.Unlock()
		return attachmentsReply{OK: true, Alias: alias}, nil

	case "append_chunk":
		realID := t.lookupRealID(a.Alias)
		if realID == "" {
			return attachmentsReply{OK: false, Error: "unknown alias"}, nil
		}
		data := attPayloadBytes(a.Payload)
		offset := int64(0)
		if a.BadOffset {
			offset = 99
		}
		if a.Oversize {
			data = append(data, []byte("extra-overflow-bytes")...)
		}
		if _, err := t.store.AppendChunk(caller, realID, offset, data); err != nil {
			return attachmentsReply{OK: false, Error: err.Error(), Alias: a.Alias}, nil
		}
		t.mu.Lock()
		if t.aliasState[a.Alias] == "inflight" {
			t.aliasState[a.Alias] = "ready"
		}
		t.mu.Unlock()
		return attachmentsReply{OK: true, Alias: a.Alias}, nil

	case "commit_upload":
		realID := t.lookupRealID(a.Alias)
		if realID == "" {
			return attachmentsReply{OK: false, Error: "unknown alias"}, nil
		}
		res, err := t.store.CommitUpload(ctx, caller, realID)
		if err != nil {
			return attachmentsReply{OK: false, Error: err.Error(), Alias: a.Alias}, nil
		}
		finalAlias := t.registerRealID(res.UploadID, caller)
		_, statErr := os.Stat(res.Path)
		t.mu.Lock()
		t.aliasState[a.Alias] = "committed"
		t.aliasState[finalAlias] = "committed"
		t.aliasPath[finalAlias] = res.Path
		t.mu.Unlock()
		rootPrefix := strings.ToLower(filepath.Clean(t.store.RootDir())) + string(filepath.Separator)
		within := strings.HasPrefix(strings.ToLower(filepath.Clean(res.Path)), rootPrefix)
		return attachmentsReply{
			OK:            true,
			Alias:         finalAlias,
			SanitizedName: res.Name,
			PathExists:    statErr == nil,
			ValidUTF8:     utf8.ValidString(res.Name),
			WithinRoot:    within,
		}, nil

	case "abort_upload":
		realID := t.lookupRealID(a.Alias)
		if realID == "" {
			return attachmentsReply{OK: false, Error: "unknown alias"}, nil
		}
		if err := t.store.AbortUpload(caller, realID); err != nil {
			return attachmentsReply{OK: false, Error: err.Error(), Alias: a.Alias}, nil
		}
		t.mu.Lock()
		t.aliasState[a.Alias] = "aborted"
		t.mu.Unlock()
		return attachmentsReply{OK: true, Alias: a.Alias}, nil

	case "upload_bytes":
		res, err := t.store.UploadBytes(ctx, caller, a.Name, attPayloadBytes(a.Payload))
		if err != nil {
			return attachmentsReply{OK: false, Error: err.Error(), SanitizedName: attachments.SanitizeFilename(a.Name)}, nil
		}
		finalAlias := t.registerRealID(res.UploadID, caller)
		_, statErr := os.Stat(res.Path)
		t.mu.Lock()
		t.aliasState[finalAlias] = "committed"
		t.aliasPath[finalAlias] = res.Path
		t.mu.Unlock()
		rootPrefix := strings.ToLower(filepath.Clean(t.store.RootDir())) + string(filepath.Separator)
		within := strings.HasPrefix(strings.ToLower(filepath.Clean(res.Path)), rootPrefix)
		return attachmentsReply{
			OK:            true,
			Alias:         finalAlias,
			SanitizedName: res.Name,
			PathExists:    statErr == nil,
			ValidUTF8:     utf8.ValidString(res.Name),
			WithinRoot:    within,
		}, nil

	case "claim":
		targetID := a.RawID
		if targetID == "" {
			targetID = t.lookupRealID(a.Alias)
		}
		if t.bug == "skip-claim-sweep-check" {
			_, err := t.db.ExecContext(
				ctx,
				`INSERT OR IGNORE INTO chat_attachment_claims (upload_id, session_id, claimed_at) VALUES (?, ?, ?)`,
				targetID, a.Session, journal.FormatTime(t.clock.Now()),
			)
			if err != nil {
				return attachmentsReply{OK: false, Error: err.Error()}, nil
			}
			return attachmentsReply{OK: true, Alias: a.Alias}, nil
		}
		if err := t.store.Claim(ctx, a.Session, []string{targetID}); err != nil {
			return attachmentsReply{OK: false, Error: err.Error(), Alias: a.Alias}, nil
		}
		return attachmentsReply{OK: true, Alias: a.Alias}, nil

	case "delete_session":
		if _, err := t.db.ExecContext(ctx, `DELETE FROM chat_sessions WHERE id = ?`, a.Session); err != nil {
			return attachmentsReply{OK: false, Error: err.Error()}, nil
		}
		return attachmentsReply{OK: true}, nil

	case "recreate_session":
		err := t.journal.CreateSession(ctx, journal.Session{
			ID:           a.Session,
			WorkspaceDir: t.dir,
			ProviderKind: "codex",
			Title:        "Att " + a.Session,
		}, "ep-1")
		if err != nil {
			return attachmentsReply{OK: false, Error: err.Error()}, nil
		}
		return attachmentsReply{OK: true}, nil

	case "advance_clock":
		h := a.Hours
		if h <= 0 {
			h = 2
		}
		t.clock.Advance(time.Duration(h) * time.Hour)
		return attachmentsReply{OK: true}, nil

	case "sweep":
		if _, err := t.store.Sweep(ctx); err != nil {
			return attachmentsReply{OK: false, Error: err.Error()}, nil
		}
		return attachmentsReply{OK: true}, nil

	case "seed_sweep_row":
		realID := a.RawID
		if realID == "" {
			realID = t.lookupRealID(a.Alias)
		}
		_, err := t.db.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO chat_attachment_sweeps (upload_id, started_at) VALUES (?, ?)`,
			realID, journal.FormatTime(t.clock.Now()),
		)
		if err != nil {
			return attachmentsReply{OK: false, Error: err.Error()}, nil
		}
		return attachmentsReply{OK: true, Alias: a.Alias}, nil

	case "check_paste":
		switch a.PasteKind {
		case "valid":
			r := attachments.RestorePastes(t.pasteRoot, []string{filepath.Join(t.pasteRoot, "ok.png")})
			return attachmentsReply{OK: true, Kept: len(r) == 1 && r[0].Kept}, nil
		case "extended_valid":
			p := filepath.Join(t.pasteRoot, "ok.png")
			if runtime.GOOS == "windows" {
				p = `\\?\` + p
			}
			r := attachments.RestorePastes(t.pasteRoot, []string{p})
			return attachmentsReply{OK: true, Kept: len(r) == 1 && r[0].Kept}, nil
		case "traversal":
			r := attachments.RestorePastes(t.pasteRoot, []string{filepath.Join(t.pasteRoot, "..", "outside", "secret.txt")})
			return attachmentsReply{OK: true, Kept: len(r) == 1 && r[0].Kept}, nil
		case "junction_inside":
			if !t.juncReady {
				return attachmentsReply{OK: true, Kept: false, JunctionTested: false}, nil
			}
			r := attachments.RestorePastes(t.pasteRoot, []string{filepath.Join(t.juncInside, "secret.txt")})
			return attachmentsReply{OK: true, Kept: len(r) == 1 && r[0].Kept, JunctionTested: true}, nil
		case "junction_root":
			if !t.juncReady {
				return attachmentsReply{OK: true, Kept: false, JunctionTested: false}, nil
			}
			r := attachments.RestorePastes(t.juncRoot, []string{filepath.Join(t.juncRoot, "secret.txt")})
			return attachmentsReply{OK: true, Kept: len(r) == 1 && r[0].Kept, JunctionTested: true}, nil
		default:
			return attachmentsReply{OK: false, Error: "unknown pasteKind"}, nil
		}

	default:
		return nil, fmt.Errorf("unknown chat_attachments op %q", a.Op)
	}
}

func (t *attachmentsTarget) Observe(ctx context.Context) (any, error) {
	t.mu.Lock()
	var inflight, ready, committed, onDisk []string
	for alias, realID := range t.aliasToReal {
		switch t.aliasState[alias] {
		case "inflight":
			inflight = append(inflight, alias)
		case "ready":
			ready = append(ready, alias)
		case "committed":
			committed = append(committed, alias)
		}
		p := t.aliasPath[alias]
		if p == "" {
			p = filepath.Join(t.store.RootDir(), realID, attachments.PartFileName)
		}
		if _, err := os.Stat(p); err == nil {
			onDisk = append(onDisk, alias)
		}
	}
	realToAlias := make(map[string]string, len(t.realToAlias))
	for k, v := range t.realToAlias {
		realToAlias[k] = v
	}
	t.mu.Unlock()
	sort.Strings(inflight)
	sort.Strings(ready)
	sort.Strings(committed)
	sort.Strings(onDisk)

	claims := make(map[string][]string)
	if rows, err := t.db.QueryContext(ctx, `SELECT upload_id, session_id FROM chat_attachment_claims ORDER BY upload_id, session_id`); err == nil {
		for rows.Next() {
			var uid, sid string
			if rows.Scan(&uid, &sid) == nil {
				key := uid
				if al, ok := realToAlias[uid]; ok {
					key = al
				}
				claims[key] = append(claims[key], sid)
			}
		}
		_ = rows.Close()
	}

	sweeping := []string{}
	if rows, err := t.db.QueryContext(ctx, `SELECT upload_id FROM chat_attachment_sweeps ORDER BY upload_id`); err == nil {
		for rows.Next() {
			var uid string
			if rows.Scan(&uid) == nil {
				if al, ok := realToAlias[uid]; ok {
					sweeping = append(sweeping, al)
				} else {
					sweeping = append(sweeping, uid)
				}
			}
		}
		_ = rows.Close()
	}
	sort.Strings(sweeping)

	sessList := []string{}
	if rows, err := t.db.QueryContext(ctx, `SELECT id FROM chat_sessions ORDER BY id`); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				sessList = append(sessList, id)
			}
		}
		_ = rows.Close()
	}

	outBytes, err := os.ReadFile(filepath.Join(t.outsideDir, "secret.txt"))
	return attachmentsSnap{
		InFlightAliases:  nonNilSlice(inflight),
		ReadyAliases:     nonNilSlice(ready),
		CommittedAliases: nonNilSlice(committed),
		ExistingOnDisk:   nonNilSlice(onDisk),
		ClaimsByAlias:    claims,
		SweepingAliases:  sweeping,
		ActiveSessions:   sessList,
		OutsideIntact:    err == nil && string(outBytes) == "top-secret",
	}, nil
}

func (t *attachmentsTarget) Close() error {
	t.mu.Lock()
	var toAbort [][2]string
	for al, realID := range t.aliasToReal {
		if t.aliasState[al] == "inflight" || t.aliasState[al] == "ready" {
			toAbort = append(toAbort, [2]string{t.aliasOwner[al], realID})
		}
	}
	t.mu.Unlock()
	for _, pair := range toAbort {
		_ = t.store.AbortUpload(pair[0], pair[1])
	}
	if t.juncReady {
		_ = os.Remove(t.juncInside)
		_ = os.Remove(t.juncRoot)
	}
	var err error
	if t.db != nil {
		err = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		if rmErr := os.RemoveAll(t.dir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && err == nil {
			err = rmErr
		}
	}
	return err
}

type tbTrackedHandle struct {
	text    string
	handle  *termback.SendHandle
	done    bool
	outcome termback.SubmissionOutcome
}

type tbPTYWriter struct {
	mu                sync.Mutex
	pendingDraft      map[string]string
	submitted         []string
	interleaved       bool
	interleaveDetail  string
	bodyWrittenNotify map[string]chan struct{}
	stopEscCount      map[string]int
}

func newTBPTYWriter() *tbPTYWriter {
	return &tbPTYWriter{
		pendingDraft:      make(map[string]string),
		bodyWrittenNotify: make(map[string]chan struct{}),
		stopEscCount:      make(map[string]int),
	}
}

func (w *tbPTYWriter) expectBody(tag string) chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	ch := make(chan struct{}, 1)
	w.bodyWrittenNotify[tag] = ch
	return ch
}

func (w *tbPTYWriter) Write(_ context.Context, ptyID, data string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	clearBurst := termback.BuildClearInput(termback.MaxClearInputLines)
	switch {
	case data == termback.EnterKey:
		w.submitted = append(w.submitted, w.pendingDraft[ptyID])
		w.pendingDraft[ptyID] = ""
	case data == clearBurst:
		w.pendingDraft[ptyID] = ""
	case data == termback.EscapeKey:
		w.stopEscCount[ptyID]++
	case data == "1":
	default:
		if prev := w.pendingDraft[ptyID]; prev != "" {
			w.interleaved = true
			w.interleaveDetail = fmt.Sprintf("body %q written while %q still unsubmitted on %s", data, prev, ptyID)
		}
		w.pendingDraft[ptyID] = data
		for tag, ch := range w.bodyWrittenNotify {
			if strings.Contains(data, tag) {
				select {
				case ch <- struct{}{}:
				default:
				}
				delete(w.bodyWrittenNotify, tag)
			}
		}
	}
	return nil
}

type termbackTarget struct {
	dir          string
	ownDir       bool
	bug          string
	ptyQ         *termback.PTYSendQueue
	ptyLog       *tbPTYWriter
	handles      map[string]*tbTrackedHandle
	mu           sync.Mutex
	codexFile    string
	piFile       string
	agyFile      string
	codexWatcher *termback.Watcher
	piWatcher    *termback.Watcher
	agyWatcher   *termback.Watcher
	codexEvents  []string
	piEvents     []string
	agyEvents    []string
}

type termbackAction struct {
	Op        string `json:"op"`
	Slot      string `json:"slot,omitempty"`
	Text      string `json:"text,omitempty"`
	Slow      bool   `json:"slow,omitempty"`
	KeepInput bool   `json:"keepInput,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Kind      string `json:"kind,omitempty"`
}

type termbackReply struct {
	OK               bool     `json:"ok"`
	Error            string   `json:"error,omitempty"`
	Interleaved      bool     `json:"interleaved"`
	InterleaveDetail string   `json:"interleaveDetail,omitempty"`
	Submitted        []string `json:"submitted,omitempty"`
	SubmittedHandles []string `json:"submittedHandles,omitempty"`
	EscCount         int      `json:"escCount"`
	PasteHasRawEsc   bool     `json:"pasteHasRawEsc"`
	DecodedTexts     []string `json:"decodedTexts,omitempty"`
	TailMatchesFull  bool     `json:"tailMatchesFull"`
}

type termbackSnap struct {
	PendingSlots []string `json:"pendingSlots"`
	Interleaved  bool     `json:"interleaved"`
}

func openTermbackTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	writer := newTBPTYWriter()
	ptyQ := termback.NewPTYSendQueue(writer, time.Millisecond, 3*time.Millisecond)
	codexFile := filepath.Join(dir, "codex.jsonl")
	piFile := filepath.Join(dir, "pi.jsonl")
	agyFile := filepath.Join(dir, "agy.jsonl")
	_ = os.WriteFile(codexFile, nil, 0o600)
	_ = os.WriteFile(piFile, nil, 0o600)
	_ = os.WriteFile(agyFile, nil, 0o600)

	t := &termbackTarget{
		dir:       dir,
		ownDir:    ownDir,
		bug:       req.Bug,
		ptyQ:      ptyQ,
		ptyLog:    writer,
		handles:   make(map[string]*tbTrackedHandle),
		codexFile: codexFile,
		piFile:    piFile,
		agyFile:   agyFile,
	}
	t.codexWatcher, err = termback.NewWatcher(termback.WatchConfig{
		Agent:        "codex",
		FilePath:     codexFile,
		InitialLimit: 2,
		MaxLineBytes: 512,
		BatchSize:    2,
		Callbacks: termback.WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) {
				t.codexEvents = tbExtractTexts(msgs)
			},
			OnAppend: func(msgs []sessions.ChatMessage) {
				t.codexEvents = append(t.codexEvents, tbExtractTexts(msgs)...)
			},
			OnReplace: func(msgs []sessions.ChatMessage, _ bool, _ int64) {
				t.codexEvents = tbExtractTexts(msgs)
			},
		},
	})
	if err != nil {
		return nil, err
	}
	t.piWatcher, err = termback.NewWatcher(termback.WatchConfig{
		Agent:        "pi",
		FilePath:     piFile,
		MaxLineBytes: 512,
		Callbacks: termback.WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) { t.piEvents = tbExtractTexts(msgs) },
			OnReplace:         func(msgs []sessions.ChatMessage, _ bool, _ int64) { t.piEvents = tbExtractTexts(msgs) },
		},
	})
	if err != nil {
		return nil, err
	}
	t.agyWatcher, err = termback.NewWatcher(termback.WatchConfig{
		Agent:        "agy",
		FilePath:     agyFile,
		MaxLineBytes: 512,
		Callbacks: termback.WatchCallbacks{
			OnInitialSnapshot: func(msgs []sessions.ChatMessage, _ bool, _ int64) { t.agyEvents = tbExtractTexts(msgs) },
			OnAppend:          func(msgs []sessions.ChatMessage) { t.agyEvents = append(t.agyEvents, tbExtractTexts(msgs)...) },
			OnReplace:         func(msgs []sessions.ChatMessage, _ bool, _ int64) { t.agyEvents = tbExtractTexts(msgs) },
		},
	})
	if err != nil {
		return nil, err
	}
	return t, nil
}

func tbExtractTexts(msgs []sessions.ChatMessage) []string {
	out := make([]string, 0, len(msgs))
	for _, m := range msgs {
		var parts []string
		for _, b := range m.Blocks {
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		}
		out = append(out, strings.Join(parts, "|"))
	}
	return out
}

func (t *termbackTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a termbackAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "pty_enqueue":
		slot := a.Slot
		if slot == "" {
			slot = "h1"
		}
		text := a.Text
		if text == "" {
			text = "msg-" + slot
		}
		delay := 3 * time.Millisecond
		var waitCh chan struct{}
		opts := termback.SendOptions{}
		if a.Slow {
			delay = 35 * time.Millisecond
			waitCh = t.ptyLog.expectBody(text)
			emptyClear := ""
			opts.ClearInput = &emptyClear
		}
		opts.SubmitDelay = delay
		h := t.ptyQ.EnqueueMessage(ctx, "pty-1", text, opts)
		t.mu.Lock()
		t.handles[slot] = &tbTrackedHandle{text: text, handle: h}
		t.mu.Unlock()
		if waitCh != nil {
			select {
			case <-waitCh:
			case <-time.After(300 * time.Millisecond):
			}
		}
		return termbackReply{OK: true}, nil

	case "pty_cancel":
		t.mu.Lock()
		th := t.handles[a.Slot]
		t.mu.Unlock()
		if th == nil {
			return termbackReply{OK: false, Error: "unknown slot"}, nil
		}
		th.handle.Cancel(a.KeepInput)
		out, _ := th.handle.Wait()
		th.done = true
		th.outcome = out
		return termbackReply{OK: true}, nil

	case "pty_drain":
		t.mu.Lock()
		list := make([]*tbTrackedHandle, 0, len(t.handles))
		for _, th := range t.handles {
			list = append(list, th)
		}
		t.handles = make(map[string]*tbTrackedHandle)
		t.mu.Unlock()

		var submittedHandles []string
		for _, th := range list {
			if !th.done {
				out, _ := th.handle.Wait()
				th.done = true
				th.outcome = out
			}
			if th.outcome == termback.OutcomeSubmitted {
				submittedHandles = append(submittedHandles, th.text)
			}
		}
		sort.Strings(submittedHandles)
		t.ptyLog.mu.Lock()
		interleaved := t.ptyLog.interleaved
		detail := t.ptyLog.interleaveDetail
		submitted := append([]string(nil), t.ptyLog.submitted...)
		t.ptyLog.interleaved = false
		t.ptyLog.interleaveDetail = ""
		t.ptyLog.submitted = nil
		t.ptyLog.mu.Unlock()
		return termbackReply{
			OK:               true,
			Interleaved:      interleaved,
			InterleaveDetail: detail,
			Submitted:        submitted,
			SubmittedHandles: submittedHandles,
		}, nil

	case "pty_send_stop":
		t.ptyLog.mu.Lock()
		t.ptyLog.stopEscCount["pty-stop"] = 0
		t.ptyLog.mu.Unlock()
		agent := a.Agent
		if agent == "" {
			agent = "codex"
		}
		if t.bug == "double-esc-codex" && agent == "codex" {
			_ = t.ptyLog.Write(ctx, "pty-stop", termback.EscapeKey)
			_ = t.ptyLog.Write(ctx, "pty-stop", termback.EscapeKey)
			return termbackReply{OK: true, EscCount: 2}, nil
		}
		err := t.ptyQ.SendStop(ctx, "pty-stop", agent)
		t.ptyLog.mu.Lock()
		n := t.ptyLog.stopEscCount["pty-stop"]
		t.ptyLog.mu.Unlock()
		if err != nil {
			return termbackReply{OK: false, Error: err.Error(), EscCount: n}, nil
		}
		return termbackReply{OK: true, EscCount: n}, nil

	case "check_paste_bytes":
		pasted := termback.BuildPasteBytes(a.Text)
		inner := strings.TrimPrefix(pasted, termback.BracketedPasteStart)
		inner = strings.TrimSuffix(inner, termback.BracketedPasteEnd)
		return termbackReply{OK: true, PasteHasRawEsc: strings.Contains(inner, "\x1b")}, nil

	case "write_and_drain":
		switch a.Agent {
		case "codex":
			if err := t.mutateCodex(a.Kind); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			if err := t.codexWatcher.DrainNow(ctx); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			return termbackReply{
				OK:              true,
				DecodedTexts:    append([]string(nil), t.codexEvents...),
				TailMatchesFull: verifyCodexTailPages(t.codexFile),
			}, nil
		case "pi":
			if err := t.mutatePi(a.Kind); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			if err := t.piWatcher.DrainNow(ctx); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			return termbackReply{OK: true, DecodedTexts: append([]string(nil), t.piEvents...)}, nil
		case "agy":
			if err := t.mutateAgy(a.Kind); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			if err := t.agyWatcher.DrainNow(ctx); err != nil {
				return termbackReply{OK: false, Error: err.Error()}, nil
			}
			outTexts := append([]string(nil), t.agyEvents...)
			if t.bug == "corrupt-agy-decode" && len(outTexts) > 0 {
				outTexts[0] = "corrupted-user-text"
			}
			return termbackReply{OK: true, DecodedTexts: outTexts}, nil
		default:
			return termbackReply{OK: false, Error: "unknown agent"}, nil
		}

	default:
		return nil, fmt.Errorf("unknown chat_termback op %q", a.Op)
	}
}

func (t *termbackTarget) mutateCodex(kind string) error {
	switch kind {
	case "append":
		line := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"user_message","message":"c-%d"}}`+"\n", len(t.codexEvents)+1)
		return appendToFile(t.codexFile, line)
	case "oversized_and_ok":
		big := fmt.Sprintf(`{"type":"event_msg","payload":{"type":"user_message","message":"%s"}}`+"\n", strings.Repeat("X", 800))
		okLine := `{"type":"event_msg","payload":{"type":"agent_message","message":"after-big"}}` + "\n"
		return appendToFile(t.codexFile, big+okLine)
	case "rewrite_same_size":
		line := `{"type":"event_msg","payload":{"type":"user_message","message":"rewrit"}}` + "\n"
		if info, err := os.Stat(t.codexFile); err == nil {
			_ = os.WriteFile(t.codexFile, []byte(line), 0o600)
			_ = os.Chtimes(t.codexFile, info.ModTime(), info.ModTime())
			return nil
		}
		return os.WriteFile(t.codexFile, []byte(line), 0o600)
	default:
		return nil
	}
}

func (t *termbackTarget) mutatePi(kind string) error {
	switch kind {
	case "branch_switch":
		content := strings.Join([]string{
			`{"type":"session","version":2,"id":"p1","cwd":"/repo"}`,
			`{"id":"u1","parentId":null,"type":"message","message":{"role":"user","content":"u1"}}`,
			`{"id":"a1","parentId":"u1","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"abandoned"}]}}`,
			`{"id":"a2","parentId":"u1","type":"message","message":{"role":"assistant","content":[{"type":"text","text":"active"}]}}`,
		}, "\n") + "\n"
		return os.WriteFile(t.piFile, []byte(content), 0o600)
	case "compaction":
		content := strings.Join([]string{
			`{"type":"session","version":2,"id":"p2","cwd":"/repo"}`,
			`{"id":"u1","parentId":null,"type":"message","message":{"role":"user","content":"old"}}`,
			`{"id":"u2","parentId":"u1","type":"message","message":{"role":"user","content":"kept"}}`,
			`{"id":"c1","parentId":"u2","type":"compaction","firstKeptEntryId":"u2","summary":"sum"}`,
			`{"id":"u3","parentId":"c1","type":"message","message":{"role":"user","content":"newest"}}`,
		}, "\n") + "\n"
		return os.WriteFile(t.piFile, []byte(content), 0o600)
	default:
		return nil
	}
}

func (t *termbackTarget) mutateAgy(kind string) error {
	if kind != "meta_closer" {
		return nil
	}
	l1 := `{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","content":` +
		`"<USER_REQUEST>hello agy</USER_REQUEST><ADDITIONAL_METADATA>literal </USER_REQUEST></ADDITIONAL_METADATA>"}` + "\n"
	l2 := `{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","content":"reply agy"}` + "\n"
	return os.WriteFile(t.agyFile, []byte(l1+l2), 0o600)
}

func verifyCodexTailPages(filePath string) bool {
	full, err := sessions.ReadTranscriptTail(filePath, 0, sessions.DecodeCodexLine, false, 0)
	if err != nil {
		return false
	}
	var paged []sessions.ChatMessage
	var endOffset int64
	for range 100 {
		page, err := sessions.ReadTranscriptTail(filePath, 1, sessions.DecodeCodexLine, false, endOffset)
		if err != nil {
			return false
		}
		paged = append(page.Messages, paged...)
		if !page.HasMore || page.BeforeOffset <= 0 {
			break
		}
		endOffset = page.BeforeOffset
	}
	return tbMsgSig(full.Messages) == tbMsgSig(paged)
}

func tbMsgSig(msgs []sessions.ChatMessage) string {
	ids := make([]string, len(msgs))
	for i, m := range msgs {
		ids[i] = m.ID + ":" + string(m.Role) + ":" + string(m.Source)
	}
	return strings.Join(ids, ",")
}

func (t *termbackTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	slots := make([]string, 0, len(t.handles))
	for k := range t.handles {
		slots = append(slots, k)
	}
	sort.Strings(slots)
	t.mu.Unlock()
	t.ptyLog.mu.Lock()
	interleaved := t.ptyLog.interleaved
	t.ptyLog.mu.Unlock()
	return termbackSnap{PendingSlots: slots, Interleaved: interleaved}, nil
}

func (t *termbackTarget) Close() error {
	if t.codexWatcher != nil {
		t.codexWatcher.Close()
	}
	if t.piWatcher != nil {
		t.piWatcher.Close()
	}
	if t.agyWatcher != nil {
		t.agyWatcher.Close()
	}
	t.ptyQ.CancelAll("pty-1", true)
	t.mu.Lock()
	for _, th := range t.handles {
		if !th.done {
			_, _ = th.handle.Wait()
		}
	}
	t.mu.Unlock()
	if t.ownDir && t.dir != "" {
		if err := os.RemoveAll(t.dir); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

type journalPaginationTarget struct {
	dir     string
	ownDir  bool
	bug     string
	db      *sql.DB
	clock   *fakeClock
	journal *journal.Store
	rewind  *checkpoints.RewindOrchestrator
	opSeq   atomic.Int64
	itemSeq atomic.Int64
}

type pageAction struct {
	Op       string `json:"op"`
	Subagent string `json:"subagent,omitempty"`
	SameSeq  bool   `json:"sameSeq,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	ItemID   string `json:"itemId,omitempty"`
}

type pageReply struct {
	OK            bool     `json:"ok"`
	Error         string   `json:"error,omitempty"`
	PagedItemIDs  []string `json:"pagedItemIds,omitempty"`
	AllItemIDs    []string `json:"allItemIds,omitempty"`
	SplitSeqGroup bool     `json:"splitSeqGroup"`
	SplitSubGroup bool     `json:"splitSubGroup"`
}

type pageSnap struct {
	ParentItemIDs []string `json:"parentItemIds"`
}

func openJournalPaginationTarget(ctx context.Context, req openRequest) (targetInstance, error) {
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
	if err := js.CreateSession(ctx, journal.Session{
		ID:           "parent",
		WorkspaceDir: dir,
		ProviderKind: "codex",
		Title:        "Pagination Chat",
	}, "ep-1"); err != nil {
		_ = db.Close()
		return nil, err
	}
	seed := []journal.Item{
		{
			SessionID: "parent", Epoch: "ep-1", ItemID: "u1", Ordinal: 1, Revision: 1, Sequence: 1,
			Kind: journal.ItemKindMessage, Role: "user", LifecycleState: "completed", PayloadJSON: `{"text":"q1"}`,
		},
		{
			SessionID: "parent", Epoch: "ep-1", ItemID: "a1", Ordinal: 2, Revision: 1, Sequence: 2,
			Kind: journal.ItemKindMessage, Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"text":"a1"}`,
		},
		{
			SessionID: "parent", Epoch: "ep-1", ItemID: "u2", Ordinal: 3, Revision: 1, Sequence: 3,
			Kind: journal.ItemKindMessage, Role: "user", LifecycleState: "completed", PayloadJSON: `{"text":"q2"}`,
		},
		{
			SessionID: "parent", Epoch: "ep-1", ItemID: "a2", Ordinal: 4, Revision: 1, Sequence: 4,
			Kind: journal.ItemKindMessage, Role: "assistant", LifecycleState: "completed", PayloadJSON: `{"text":"a2"}`,
		},
	}
	for _, it := range seed {
		if err := js.UpsertItem(ctx, it); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
	t := &journalPaginationTarget{dir: dir, ownDir: ownDir, bug: req.Bug, db: db, clock: clk, journal: js, rewind: rw}
	t.itemSeq.Store(4)
	return t, nil
}

func (t *journalPaginationTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a pageAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "append_item":
		st, err := t.journal.GetState(ctx, "parent")
		if err != nil {
			return pageReply{OK: false, Error: err.Error()}, nil
		}
		n := t.itemSeq.Add(1)
		seq := st.LastSequence + 1
		if a.SameSeq && st.LastSequence > 0 {
			seq = st.LastSequence
		}
		it := journal.Item{
			SessionID:      "parent",
			Epoch:          st.Epoch,
			ItemID:         fmt.Sprintf("it-%d", n),
			Ordinal:        n,
			Revision:       1,
			Sequence:       seq,
			Kind:           journal.ItemKindMessage,
			Role:           "assistant",
			LifecycleState: "completed",
			PayloadJSON:    fmt.Sprintf(`{"text":"msg-%d"}`, n),
		}
		if a.Subagent != "" {
			it.ProducerAgentID = a.Subagent
			it.ProducerParentRef = "grp-" + a.Subagent
		}
		if err := t.journal.UpsertItem(ctx, it); err != nil {
			return pageReply{OK: false, Error: err.Error()}, nil
		}
		return pageReply{OK: true}, nil

	case "paginate_check":
		limit := a.Limit
		if limit <= 0 {
			limit = 2
		}
		var collected []journal.Item
		var beforeSeq int64
		var pageEpoch string
		splitSeq := false
		splitSub := false
		for guard := 0; guard < 50; guard++ {
			pg, err := t.journal.ReadHistoryPage(ctx, "parent", journal.HistoryPageRequest{
				BeforeSequence: beforeSeq,
				Limit:          limit,
			})
			if err != nil {
				return pageReply{OK: false, Error: err.Error()}, nil
			}
			if guard == 0 {
				pageEpoch = pg.Epoch
			}
			if len(collected) > 0 && len(pg.Items) > 0 {
				if pg.Items[len(pg.Items)-1].Sequence == collected[0].Sequence {
					splitSeq = true
				}
				prevSubs := make(map[string]bool)
				for _, it := range collected {
					if it.ProducerParentRef != "" {
						prevSubs[it.ProducerParentRef] = true
					}
				}
				for _, it := range pg.Items {
					if it.ProducerParentRef != "" && prevSubs[it.ProducerParentRef] {
						splitSub = true
					}
				}
			}
			collected = append(pg.Items, collected...)
			if !pg.HasMoreBefore || pg.BeforeSequence <= 0 {
				break
			}
			beforeSeq = pg.BeforeSequence
		}
		var allIDs []string
		if rows, err := t.db.QueryContext(ctx, `
			SELECT item_id FROM chat_items
			WHERE session_id = 'parent' AND epoch = ?
			ORDER BY sequence ASC, ordinal ASC, item_id ASC`, pageEpoch); err == nil {
			for rows.Next() {
				var id string
				if rows.Scan(&id) == nil {
					allIDs = append(allIDs, id)
				}
			}
			_ = rows.Close()
		}
		pagedIDs := make([]string, len(collected))
		for i, it := range collected {
			pagedIDs[i] = it.ItemID
		}
		if t.bug == "drop-last-paged-item" && len(pagedIDs) > 0 {
			pagedIDs = pagedIDs[:len(pagedIDs)-1]
		}
		return pageReply{
			OK:            true,
			PagedItemIDs:  pagedIDs,
			AllItemIDs:    allIDs,
			SplitSeqGroup: splitSeq,
			SplitSubGroup: splitSub,
		}, nil

	case "execute_rewind":
		st, err := t.journal.GetState(ctx, "parent")
		if err != nil {
			return pageReply{OK: false, Error: err.Error()}, nil
		}
		itemID := a.ItemID
		if itemID == "" {
			itemID = "u2"
		}
		_, err = t.rewind.ExecuteRewind(ctx, checkpoints.RewindRequest{
			OperationID:   fmt.Sprintf("rw-%d", t.opSeq.Add(1)),
			CallerKey:     "tear",
			SessionID:     "parent",
			ItemID:        itemID,
			ExpectedEpoch: st.Epoch,
		}, checkpoints.RewindHooks{
			RevertProvider: func(context.Context, checkpoints.RewindRecord) (checkpoints.RewindProviderOutcome, error) {
				return checkpoints.RewindProviderOutcome{OK: true}, nil
			},
		})
		if err != nil {
			return pageReply{OK: false, Error: err.Error()}, nil
		}
		return pageReply{OK: true}, nil

	default:
		return nil, fmt.Errorf("unknown chat_journal_pagination op %q", a.Op)
	}
}

func (t *journalPaginationTarget) Observe(ctx context.Context) (any, error) {
	st, err := t.journal.GetState(ctx, "parent")
	if err != nil {
		return nil, err
	}
	var parentIDs []string
	if rows, err := t.db.QueryContext(ctx, `
		SELECT item_id FROM chat_items WHERE session_id = 'parent' AND epoch = ?
		ORDER BY sequence ASC, ordinal ASC, item_id ASC`, st.Epoch); err == nil {
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				parentIDs = append(parentIDs, id)
			}
		}
		_ = rows.Close()
	}
	return pageSnap{ParentItemIDs: nonNilSlice(parentIDs)}, nil
}

func (t *journalPaginationTarget) Close() error {
	var err error
	if t.db != nil {
		err = t.db.Close()
		t.db = nil
	}
	if t.ownDir && t.dir != "" {
		if rmErr := os.RemoveAll(t.dir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) && err == nil {
			err = rmErr
		}
	}
	return err
}
