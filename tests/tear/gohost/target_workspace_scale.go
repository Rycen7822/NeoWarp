package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

func init() {
	registerTarget("workspace_sessions", openSessionsTarget)
}

type sessionsTarget struct {
	dir                    string
	ownDir                 bool
	bug                    string
	clock                  *fakeClock
	projDir                string
	codexHome              string
	piDir                  string
	transcript             string
	reader                 *sessions.TranscriptReader
	chatReader             *sessions.IncrementalChatReader
	mu                     sync.Mutex
	fileSeq                atomic.Int64
	msgSeq                 atomic.Int64
	hasPartial             bool
	partialOffset          int64
	readerTruncatedPending bool
	expectedMsgs           []string
	collectedChat          []string
	createdIDs             map[string]map[string]bool
	boundIDs               map[string][]domain.Identity
}

type sessAction struct {
	Op       string `json:"op"`
	Provider string `json:"provider,omitempty"`
	ID       string `json:"id,omitempty"`
	Text     string `json:"text,omitempty"`
}

type sessReply struct {
	OK             bool   `json:"ok"`
	Error          string `json:"error,omitempty"`
	UnboundOutcome string `json:"unboundOutcome,omitempty"`
	UnboundID      string `json:"unboundId,omitempty"`
	TailValid      bool   `json:"tailValid,omitempty"`
	TailDetail     string `json:"tailDetail,omitempty"`
	AppendValid    bool   `json:"appendValid,omitempty"`
	AppendDetail   string `json:"appendDetail,omitempty"`
}

type sessSnap struct {
	TranscriptHasPartial    bool           `json:"transcriptHasPartial"`
	ReaderOffset            int64          `json:"readerOffset"`
	ReaderPassedPartial     bool           `json:"readerPassedPartial"`
	ChatBoundaryMatchesDisk bool           `json:"chatBoundaryMatchesDisk"`
	UnboundCounts           map[string]int `json:"unboundCounts"`
}

func openSessionsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	clk := newFakeClock()
	projDir := filepath.Join(dir, "proj")
	codexHome := filepath.Join(dir, "codex_home")
	piDir := filepath.Join(dir, "pi_home")
	for _, d := range []string{projDir, codexHome, piDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}

	transcriptPath := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(transcriptPath, nil, 0o644); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	return &sessionsTarget{
		dir:        dir,
		ownDir:     ownDir,
		bug:        req.Bug,
		clock:      clk,
		projDir:    projDir,
		codexHome:  codexHome,
		piDir:      piDir,
		transcript: transcriptPath,
		reader:     sessions.NewTranscriptReader(transcriptPath, domain.ProviderPi),
		chatReader: sessions.NewIncrementalChatReader(transcriptPath, sessions.DecodePiLine, 256, 2),
		createdIDs: map[string]map[string]bool{"pi": {}, "codex": {}},
		boundIDs:   map[string][]domain.Identity{"pi": nil, "codex": nil},
	}, nil
}

func piUserLine(id, text string, ts time.Time) string {
	b, _ := json.Marshal(map[string]any{
		"type":      "message",
		"id":        id,
		"timestamp": ts.UTC().Format(time.RFC3339Nano),
		"message":   map[string]any{"role": "user", "content": text},
	})
	return string(b)
}

func (t *sessionsTarget) makeDiscoveryQuery(prov string) sessions.Query {
	return sessions.Query{
		Directory:   t.projDir,
		Home:        t.dir,
		Provider:    domain.Provider(prov),
		Environment: map[string]string{"CODEX_HOME": t.codexHome, "PI_CODING_AGENT_DIR": t.piDir},
		Now:         t.clock.Now,
	}
}

func (t *sessionsTarget) Act(_ context.Context, raw json.RawMessage) (any, error) {
	var a sessAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "discover_add_session":
		t.mu.Lock()
		defer t.mu.Unlock()
		now := t.clock.Now()
		seq := t.fileSeq.Add(1)
		switch a.Provider {
		case "pi":
			if t.createdIDs["pi"][a.ID] {
				return sessReply{OK: true}, nil
			}
			sessDir := filepath.Join(t.piDir, "sessions", "sub")
			_ = os.MkdirAll(sessDir, 0o755)
			fp := filepath.Join(sessDir, fmt.Sprintf("%s-%d.jsonl", a.ID, seq))
			line, _ := json.Marshal(map[string]any{
				"type": "session", "id": a.ID, "cwd": t.projDir, "timestamp": now.Format(time.RFC3339Nano),
			})
			if err := os.WriteFile(fp, append(line, '\n'), 0o644); err != nil {
				return sessReply{OK: false, Error: err.Error()}, nil
			}
			t.createdIDs["pi"][a.ID] = true
		case "codex":
			if t.createdIDs["codex"][a.ID] {
				return sessReply{OK: true}, nil
			}
			sessDir := filepath.Join(t.codexHome, "sessions", now.Format("2006"), now.Format("01"), now.Format("02"))
			_ = os.MkdirAll(sessDir, 0o755)
			fp := filepath.Join(sessDir, fmt.Sprintf("%s-%d.jsonl", a.ID, seq))
			line, _ := json.Marshal(map[string]any{
				"type": "session_meta",
				"payload": map[string]any{
					"id": a.ID, "cwd": t.projDir, "timestamp": now.Format(time.RFC3339Nano),
				},
			})
			if err := os.WriteFile(fp, append(line, '\n'), 0o644); err != nil {
				return sessReply{OK: false, Error: err.Error()}, nil
			}
			t.createdIDs["codex"][a.ID] = true
		}
		return sessReply{OK: true}, nil

	case "discover_bind":
		t.mu.Lock()
		defer t.mu.Unlock()
		if !t.createdIDs[a.Provider][a.ID] {
			return sessReply{OK: true}, nil
		}
		for _, b := range t.boundIDs[a.Provider] {
			if b.ID == a.ID {
				return sessReply{OK: true}, nil
			}
		}
		t.boundIDs[a.Provider] = append(t.boundIDs[a.Provider], domain.Identity{ID: a.ID})
		return sessReply{OK: true}, nil

	case "discover_check_unbound":
		t.mu.Lock()
		bound := append([]domain.Identity(nil), t.boundIDs[a.Provider]...)
		t.mu.Unlock()
		id, err := sessions.DiscoverSingleUnbound(t.makeDiscoveryQuery(a.Provider), bound)
		switch {
		case err == nil:
			return sessReply{OK: true, UnboundOutcome: "single", UnboundID: id.ID}, nil
		case errors.Is(err, domain.ErrIdentityMissing):
			return sessReply{OK: true, UnboundOutcome: "missing"}, nil
		case errors.Is(err, domain.ErrAmbiguousIdentity):
			return sessReply{OK: true, UnboundOutcome: "ambiguous"}, nil
		default:
			return sessReply{OK: false, UnboundOutcome: "other_err", Error: err.Error()}, nil
		}

	case "transcript_append_valid":
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hasPartial {
			return sessReply{OK: true}, nil
		}
		seq := t.msgSeq.Add(1)
		txt := fmt.Sprintf("%s#%d", a.Text, seq)
		line := piUserLine(fmt.Sprintf("u-%d", seq), txt, t.clock.Advance(time.Second)) + "\n"
		if err := appendToFile(t.transcript, line); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.expectedMsgs = append(t.expectedMsgs, txt)
		return sessReply{OK: true}, nil

	case "transcript_append_partial_start":
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hasPartial {
			return sessReply{OK: true}, nil
		}
		if info, err := os.Stat(t.transcript); err == nil {
			t.partialOffset = info.Size()
		}
		if err := appendToFile(t.transcript, `{"type":"message","id":"partial-1","message":{"role":"user","content":"part`); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.hasPartial = true
		return sessReply{OK: true}, nil

	case "transcript_append_partial_finish":
		t.mu.Lock()
		defer t.mu.Unlock()
		if !t.hasPartial {
			return sessReply{OK: true}, nil
		}
		seq := t.msgSeq.Add(1)
		if err := appendToFile(t.transcript, fmt.Sprintf(`-%d"}}`+"\n", seq)); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.hasPartial = false
		t.expectedMsgs = append(t.expectedMsgs, fmt.Sprintf("part-%d", seq))
		return sessReply{OK: true}, nil

	case "transcript_append_corrupt":
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hasPartial {
			return sessReply{OK: true}, nil
		}
		if err := appendToFile(t.transcript, "{corrupt json line\n"); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		return sessReply{OK: true}, nil

	case "transcript_append_oversized":
		t.mu.Lock()
		defer t.mu.Unlock()
		if t.hasPartial {
			return sessReply{OK: true}, nil
		}
		line := `{"type":"ignored","pad":"` + strings.Repeat("X", 300) + `"}` + "\n"
		if err := appendToFile(t.transcript, line); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		return sessReply{OK: true}, nil

	case "transcript_truncate_rewrite":
		t.mu.Lock()
		defer t.mu.Unlock()
		seq := t.msgSeq.Add(1)
		txt := fmt.Sprintf("rewritten#%d", seq)
		line := piUserLine(fmt.Sprintf("u-%d", seq), txt, t.clock.Advance(time.Second)) + "\n"
		if err := os.WriteFile(t.transcript, []byte(line), 0o644); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.hasPartial = false
		t.readerTruncatedPending = true
		t.expectedMsgs = []string{txt}
		t.chatReader.Reset()
		t.collectedChat = nil
		return sessReply{OK: true}, nil

	case "transcript_reader_read":
		t.mu.Lock()
		defer t.mu.Unlock()
		if _, err := t.reader.Read(); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.readerTruncatedPending = false
		return sessReply{OK: true}, nil

	case "transcript_reader_final":
		t.mu.Lock()
		defer t.mu.Unlock()
		if _, err := t.reader.FinalRead(); err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		t.readerTruncatedPending = false
		return sessReply{OK: true}, nil

	case "chat_read_appends":
		t.mu.Lock()
		defer t.mu.Unlock()
		onBatch := func(batch []sessions.ChatMessage) {
			for _, m := range batch {
				if len(m.Blocks) > 0 {
					t.collectedChat = append(t.collectedChat, m.Blocks[0].Text)
				}
			}
		}
		rem, err := t.chatReader.ReadAppends(onBatch)
		if err != nil {
			return sessReply{OK: false, Error: err.Error()}, nil
		}
		onBatch(rem)
		valid, detail := equalStringSlices(t.collectedChat, t.expectedMsgs)
		return sessReply{OK: true, AppendValid: valid, AppendDetail: detail}, nil

	case "chat_tail_verify":
		t.mu.Lock()
		defer t.mu.Unlock()
		var pages [][]string
		var endOff int64
		for range 100 {
			res, err := sessions.ReadTranscriptTail(t.transcript, 2, sessions.DecodePiLine, false, endOff)
			if err != nil {
				return sessReply{OK: false, Error: err.Error()}, nil
			}
			var page []string
			for _, m := range res.Messages {
				if len(m.Blocks) > 0 {
					page = append(page, m.Blocks[0].Text)
				}
			}
			pages = append(pages, page)
			if !res.HasMore {
				break
			}
			if res.BeforeOffset == 0 {
				return sessReply{OK: true, TailValid: false, TailDetail: "HasMore=true with BeforeOffset=0"}, nil
			}
			endOff = res.BeforeOffset
		}
		var reconstructed []string
		if t.bug == "skip-tail-reverse" {
			for _, p := range pages {
				reconstructed = append(reconstructed, p...)
			}
		} else {
			for i := len(pages) - 1; i >= 0; i-- {
				reconstructed = append(reconstructed, pages[i]...)
			}
		}
		valid, detail := equalStringSlices(reconstructed, t.expectedMsgs)
		return sessReply{OK: true, TailValid: valid, TailDetail: detail}, nil

	default:
		return nil, fmt.Errorf("unknown workspace_sessions op %q", a.Op)
	}
}

func appendToFile(path, text string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(text)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func equalStringSlices(got, want []string) (bool, string) {
	if len(got) != len(want) {
		return false, fmt.Sprintf("len got=%d %v want=%d %v", len(got), got, len(want), want)
	}
	for i := range got {
		if got[i] != want[i] {
			return false, fmt.Sprintf("idx[%d] got=%q want=%q", i, got[i], want[i])
		}
	}
	return true, ""
}

func (t *sessionsTarget) Observe(_ context.Context) (any, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	cur := t.reader.Cursor()
	passedPartial := t.hasPartial && !t.readerTruncatedPending && cur.Offset > t.partialOffset
	diskFP, fpErr := sessions.BoundaryFingerprint(t.transcript, t.chatReader.Offset())
	memFP := base64.StdEncoding.EncodeToString(t.chatReader.Boundary())
	boundaryMatch := fpErr == nil && diskFP == memFP

	unbound := map[string]int{}
	for prov, created := range t.createdIDs {
		boundSet := map[string]bool{}
		for _, b := range t.boundIDs[prov] {
			boundSet[b.ID] = true
		}
		cnt := 0
		for id := range created {
			if !boundSet[id] {
				cnt++
			}
		}
		unbound[prov] = cnt
	}
	return sessSnap{
		TranscriptHasPartial:    t.hasPartial,
		ReaderOffset:            cur.Offset,
		ReaderPassedPartial:     passedPartial,
		ChatBoundaryMatchesDisk: boundaryMatch,
		UnboundCounts:           unbound,
	}, nil
}

func (t *sessionsTarget) Close() error {
	if t.ownDir && t.dir != "" {
		return os.RemoveAll(t.dir)
	}
	return nil
}
