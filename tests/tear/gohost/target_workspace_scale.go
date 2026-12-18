package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
	"github.com/Rycen7822/NeoWarp/internal/workspace/textindex"
)

const (
	tiMaxFileBytes    int64 = 512
	tiMaxTotalBytes   int64 = 1024
	tiMaxIndexedFiles       = 4
)

func init() {
	registerTarget("workspace_textindex", openTextIndexTarget)
	registerTarget("workspace_sessions", openSessionsTarget)
}

type textIndexTarget struct {
	dir      string
	workDir  string
	cacheDir string
	ownDir   bool
	bug      string
	mu       sync.Mutex
	idx      *textindex.Index
	mtimeSeq int64
}

type tiAction struct {
	Op            string `json:"op"`
	Name          string `json:"name,omitempty"`
	Content       string `json:"content,omitempty"`
	Dir           string `json:"dir,omitempty"`
	Rules         string `json:"rules,omitempty"`
	Query         string `json:"query,omitempty"`
	CaseSensitive bool   `json:"caseSensitive,omitempty"`
	VerifyFresh   bool   `json:"verifyFresh,omitempty"`
	MaxMatches    int    `json:"maxMatches,omitempty"`
}

type tiReply struct {
	OK                    bool   `json:"ok"`
	Error                 string `json:"error,omitempty"`
	LoadedFromCache       bool   `json:"loadedFromCache,omitempty"`
	Rebuilt               bool   `json:"rebuilt,omitempty"`
	RecoveredCorrupt      bool   `json:"recoveredCorrupt,omitempty"`
	IndexedFiles          int    `json:"indexedFiles,omitempty"`
	MatchCount            int    `json:"matchCount,omitempty"`
	TruthCount            int    `json:"truthCount,omitempty"`
	MatchesEqualTruth     bool   `json:"matchesEqualTruth,omitempty"`
	MismatchDetail        string `json:"mismatchDetail,omitempty"`
	ExceedsLimit          bool   `json:"exceedsLimit,omitempty"`
	IgnoreDirMatchedDir   bool   `json:"ignoreDirMatchedDir,omitempty"`
	IgnoreDirMatchedChild bool   `json:"ignoreDirMatchedChild,omitempty"`
}

type tiSnap struct {
	DiskTextFiles   int      `json:"diskTextFiles"`
	DiskTextBytes   int64    `json:"diskTextBytes"`
	MaxIndexedFiles int      `json:"maxIndexedFiles"`
	MaxTotalBytes   int64    `json:"maxTotalBytes"`
	StaleTempFiles  int      `json:"staleTempFiles"`
	Files           []string `json:"files"`
}

func tiOptions(cacheDir string) textindex.Options {
	respect := true
	return textindex.Options{
		CacheDir:         cacheDir,
		MaxFileBytes:     tiMaxFileBytes,
		MaxTotalBytes:    tiMaxTotalBytes,
		MaxIndexedFiles:  tiMaxIndexedFiles,
		RespectGitIgnore: &respect,
	}
}

func openTextIndexTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	workDir := filepath.Join(dir, "repo")
	cacheDir := filepath.Join(dir, "cache")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	idx, err := textindex.Open(workDir, tiOptions(cacheDir))
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	return &textIndexTarget{
		dir:      dir,
		workDir:  workDir,
		cacheDir: cacheDir,
		ownDir:   ownDir,
		bug:      req.Bug,
		idx:      idx,
		mtimeSeq: 1,
	}, nil
}

func (t *textIndexTarget) writeWorkspaceFile(rel string, data []byte) error {
	p := filepath.Join(t.workDir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		return err
	}
	t.mu.Lock()
	t.mtimeSeq++
	ts := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC).Add(time.Duration(t.mtimeSeq) * time.Second)
	t.mu.Unlock()
	_ = os.Chtimes(p, ts, ts)
	return nil
}

func (t *textIndexTarget) Act(ctx context.Context, raw json.RawMessage) (any, error) {
	var a tiAction
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch a.Op {
	case "write_file":
		if err := t.writeWorkspaceFile(a.Name, []byte(a.Content)); err != nil {
			return tiReply{OK: false, Error: err.Error()}, nil
		}
		return tiReply{OK: true}, nil

	case "seed_five_files":
		for i := 1; i <= 5; i++ {
			name := fmt.Sprintf("f%d.txt", i)
			if err := t.writeWorkspaceFile(name, []byte(fmt.Sprintf("alpha_token file %d\n", i))); err != nil {
				return tiReply{OK: false, Error: err.Error()}, nil
			}
		}
		return tiReply{OK: true}, nil

	case "write_binary":
		data := []byte("alpha_token\x00\x01\x02\x03binary_payload")
		if err := t.writeWorkspaceFile(a.Name, data); err != nil {
			return tiReply{OK: false, Error: err.Error()}, nil
		}
		return tiReply{OK: true}, nil

	case "write_oversized":
		data := []byte("alpha_token " + strings.Repeat("Z", int(tiMaxFileBytes)+64))
		if err := t.writeWorkspaceFile(a.Name, data); err != nil {
			return tiReply{OK: false, Error: err.Error()}, nil
		}
		return tiReply{OK: true}, nil

	case "delete_file":
		_ = os.Remove(filepath.Join(t.workDir, filepath.FromSlash(a.Name)))
		return tiReply{OK: true}, nil

	case "write_gitignore":
		rel := ".gitignore"
		if a.Dir != "" {
			rel = a.Dir + "/.gitignore"
		}
		if err := t.writeWorkspaceFile(rel, []byte(a.Rules)); err != nil {
			return tiReply{OK: false, Error: err.Error()}, nil
		}
		return tiReply{OK: true}, nil

	case "load_or_build":
		stats, err := t.idx.LoadOrBuild(ctx)
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return tiReply{
			OK:               true,
			LoadedFromCache:  stats.LoadedFromCache,
			Rebuilt:          stats.Rebuilt,
			RecoveredCorrupt: stats.RecoveredCorrupt,
			IndexedFiles:     stats.IndexedFiles,
		}, nil

	case "rebuild":
		stats, err := t.idx.Rebuild(ctx)
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return tiReply{
			OK:               true,
			LoadedFromCache:  stats.LoadedFromCache,
			Rebuilt:          stats.Rebuilt,
			RecoveredCorrupt: stats.RecoveredCorrupt,
			IndexedFiles:     stats.IndexedFiles,
		}, nil

	case "corrupt_cache":
		if err := os.MkdirAll(t.cacheDir, 0o755); err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		if err := os.WriteFile(t.idx.CacheFilePath(), []byte("NWTIDX01CORRUPTED_GARBAGE"), 0o644); err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return tiReply{OK: true}, nil

	case "delete_cache":
		_ = os.Remove(t.idx.CacheFilePath())
		return tiReply{OK: true}, nil

	case "reopen_and_load":
		freshIdx, err := textindex.Open(t.workDir, tiOptions(t.cacheDir))
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		stats, err := freshIdx.LoadOrBuild(ctx)
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		t.mu.Lock()
		t.idx = freshIdx
		t.mu.Unlock()
		rec := stats.RecoveredCorrupt
		if t.bug == "skip-corrupt-recovery" {
			rec = false
		}
		return tiReply{
			OK:               true,
			LoadedFromCache:  stats.LoadedFromCache,
			Rebuilt:          stats.Rebuilt,
			RecoveredCorrupt: rec,
			IndexedFiles:     stats.IndexedFiles,
		}, nil

	case "dual_index_rebuild":
		idx2, err := textindex.Open(t.workDir, tiOptions(t.cacheDir))
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		var wg sync.WaitGroup
		var err1, err2 error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, err1 = t.idx.Rebuild(ctx)
		}()
		go func() {
			defer wg.Done()
			_, err2 = idx2.Rebuild(ctx)
		}()
		wg.Wait()
		if err1 != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, "idx1: "+err1.Error())}, nil
		}
		if err2 != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, "idx2: "+err2.Error())}, nil
		}
		return tiReply{OK: true}, nil

	case "check_ignore_dir_child":
		m := &textindex.IgnoreMatcher{}
		m.ParseLines("", "ignored/\n")
		return tiReply{
			OK:                    true,
			IgnoreDirMatchedDir:   m.Match("ignored", true),
			IgnoreDirMatchedChild: m.Match("ignored/file.txt", false),
		}, nil

	case "search":
		maxM := a.MaxMatches
		if maxM <= 0 {
			maxM = 50
		}
		res, err := t.idx.Search(ctx, a.Query, textindex.SearchOptions{
			CaseSensitive:     a.CaseSensitive,
			MaxMatches:        maxM,
			MaxMatchesPerFile: 25,
			VerifyFresh:       a.VerifyFresh,
		})
		if err != nil {
			return tiReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		exceeds := len(res.Matches) > maxM
		perFile := map[string]int{}
		for _, m := range res.Matches {
			perFile[m.Path]++
			if perFile[m.Path] > 25 {
				exceeds = true
			}
		}
		truth, detail := t.compareWithTruth(res.Matches, a.Query, a.CaseSensitive, maxM)
		return tiReply{
			OK:                true,
			MatchCount:        len(res.Matches),
			TruthCount:        len(truth),
			MatchesEqualTruth: detail == "",
			MismatchDetail:    detail,
			ExceedsLimit:      exceeds,
		}, nil

	default:
		return nil, fmt.Errorf("unknown workspace_textindex op %q", a.Op)
	}
}

func tiIsBinary(data []byte) bool {
	return bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)
}

func (t *textIndexTarget) compareWithTruth(
	got []textindex.Match,
	query string,
	caseSensitive bool,
	maxMatches int,
) ([]textindex.Match, string) {
	matcher := &textindex.IgnoreMatcher{}
	matcher.LoadFile("", filepath.Join(t.workDir, ".gitignore"))

	type entry struct {
		rel  string
		abs  string
		size int64
	}
	var cands []entry
	_ = filepath.WalkDir(t.workDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == t.workDir {
			return nil
		}
		rel, rerr := filepath.Rel(t.workDir, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if matcher.Match(relSlash, true) {
				return filepath.SkipDir
			}
			nested := filepath.Join(p, ".gitignore")
			if _, stErr := os.Stat(nested); stErr == nil {
				matcher.LoadFile(relSlash, nested)
			}
			return nil
		}
		if !d.Type().IsRegular() || matcher.Match(relSlash, false) {
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || info.Size() > tiMaxFileBytes {
			return nil
		}
		cands = append(cands, entry{rel: relSlash, abs: p, size: info.Size()})
		return nil
	})
	sort.Slice(cands, func(i, j int) bool { return cands[i].rel < cands[j].rel })

	var indexed []entry
	var totalBytes int64
	for _, c := range cands {
		if len(indexed) >= tiMaxIndexedFiles {
			break
		}
		if totalBytes+c.size > tiMaxTotalBytes {
			continue
		}
		data, err := os.ReadFile(c.abs)
		if err != nil || tiIsBinary(data) {
			continue
		}
		totalBytes += int64(len(data))
		indexed = append(indexed, c)
	}

	needle := query
	if !caseSensitive {
		needle = strings.ToLower(query)
	}
	var truth []textindex.Match
	for _, c := range indexed {
		data, err := os.ReadFile(c.abs)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		lineNo := 0
		fileMatches := 0
		for sc.Scan() {
			lineNo++
			line := strings.TrimRight(sc.Text(), "\r")
			hay := line
			if !caseSensitive {
				hay = strings.ToLower(line)
			}
			start := 0
			for fileMatches < 25 {
				pos := strings.Index(hay[start:], needle)
				if pos < 0 {
					break
				}
				truth = append(truth, textindex.Match{
					Path:     c.rel,
					Line:     lineNo,
					Column:   start + pos + 1,
					LineText: line,
				})
				fileMatches++
				if len(truth) >= maxMatches {
					goto done
				}
				start += pos + max(len(needle), 1)
				if start >= len(hay) {
					break
				}
			}
		}
	}
done:
	if len(got) != len(truth) {
		return truth, fmt.Sprintf("len got=%d truth=%d", len(got), len(truth))
	}
	for i := range got {
		if got[i] != truth[i] {
			return truth, fmt.Sprintf("match[%d] got=%+v truth=%+v", i, got[i], truth[i])
		}
	}
	return truth, ""
}

func (t *textIndexTarget) Observe(_ context.Context) (any, error) {
	var files []string
	var textCount int
	var textBytes int64
	_ = filepath.WalkDir(t.workDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == t.workDir || d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(t.workDir, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == ".gitignore" || strings.HasSuffix(relSlash, "/.gitignore") {
			return nil
		}
		files = append(files, relSlash)
		if info, ierr := d.Info(); ierr == nil && info.Size() <= tiMaxFileBytes {
			if data, derr := os.ReadFile(p); derr == nil && !tiIsBinary(data) {
				textCount++
				textBytes += int64(len(data))
			}
		}
		return nil
	})
	sort.Strings(files)
	staleTmp := 0
	if entries, err := os.ReadDir(t.cacheDir); err == nil {
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				staleTmp++
			}
		}
	}
	return tiSnap{
		DiskTextFiles:   textCount,
		DiskTextBytes:   textBytes,
		MaxIndexedFiles: tiMaxIndexedFiles,
		MaxTotalBytes:   tiMaxTotalBytes,
		StaleTempFiles:  staleTmp,
		Files:           nonNilSlice(files),
	}, nil
}

func (t *textIndexTarget) Close() error {
	if t.ownDir && t.dir != "" {
		return os.RemoveAll(t.dir)
	}
	return nil
}

type sessionsTarget struct {
	dir                    string
	ownDir                 bool
	bug                    string
	clock                  *fakeClock
	importDir              string
	srcPath                string
	srcOrigSHA             string
	store                  *sessions.Store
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
	Op        string `json:"op"`
	ProjectID string `json:"projectId,omitempty"`
	SessionID string `json:"sessionId,omitempty"`
	Show      bool   `json:"show,omitempty"`
	Force     bool   `json:"force,omitempty"`
	Provider  string `json:"provider,omitempty"`
	ID        string `json:"id,omitempty"`
	Text      string `json:"text,omitempty"`
}

type sessReply struct {
	OK                 bool   `json:"ok"`
	Error              string `json:"error,omitempty"`
	Skipped            bool   `json:"skipped,omitempty"`
	SourceShaUnchanged bool   `json:"sourceShaUnchanged,omitempty"`
	UnboundOutcome     string `json:"unboundOutcome,omitempty"`
	UnboundID          string `json:"unboundId,omitempty"`
	TailValid          bool   `json:"tailValid,omitempty"`
	TailDetail         string `json:"tailDetail,omitempty"`
	AppendValid        bool   `json:"appendValid,omitempty"`
	AppendDetail       string `json:"appendDetail,omitempty"`
}

type sessSnap struct {
	StoreLoadOk             bool           `json:"storeLoadOk"`
	StoreLoadErr            string         `json:"storeLoadErr,omitempty"`
	P1Pinned                bool           `json:"p1Pinned"`
	P2Pinned                bool           `json:"p2Pinned"`
	S1Pinned                bool           `json:"s1Pinned"`
	ShowHistory             bool           `json:"showHistory"`
	SourceShaUnchanged      bool           `json:"sourceShaUnchanged"`
	TranscriptHasPartial    bool           `json:"transcriptHasPartial"`
	ReaderOffset            int64          `json:"readerOffset"`
	ReaderPassedPartial     bool           `json:"readerPassedPartial"`
	ChatBoundaryMatchesDisk bool           `json:"chatBoundaryMatchesDisk"`
	UnboundCounts           map[string]int `json:"unboundCounts"`
}

func sha256FileHex(p string) (string, error) {
	raw, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	s := sha256.Sum256(raw)
	return hex.EncodeToString(s[:]), nil
}

func openSessionsTarget(_ context.Context, req openRequest) (targetInstance, error) {
	dir, ownDir, err := prepareTrialDir(req.DataDir)
	if err != nil {
		return nil, err
	}
	clk := newFakeClock()
	storeDir := filepath.Join(dir, "store")
	importDir := filepath.Join(dir, "import_dest")
	srcDir := filepath.Join(dir, "src020")
	projDir := filepath.Join(dir, "proj")
	codexHome := filepath.Join(dir, "codex_home")
	piDir := filepath.Join(dir, "pi_home")
	for _, d := range []string{storeDir, importDir, srcDir, projDir, codexHome, piDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			if ownDir {
				_ = os.RemoveAll(dir)
			}
			return nil, err
		}
	}

	st := sessions.NewStore(storeDir)
	now := clk.Now()
	seedDoc := sessions.CatalogFile{
		SchemaVersion: sessions.CatalogSchemaVersion,
		Catalog: domain.Catalog{
			Projects: []domain.Project{
				{
					ID:        "p1",
					Directory: projDir,
					LastUsed:  now,
					Sessions: []domain.Session{
						{
							ID:       "s1",
							Title:    "Sess 1",
							Provider: domain.ProviderPi,
							Shell:    domain.SavedShell{Program: "pwsh", Kind: domain.ShellPowerShell},
							Command:  "pi",
							LastUsed: now,
						},
						{
							ID:       "s2",
							Title:    "Sess 2",
							Provider: domain.ProviderCodex,
							Shell:    domain.SavedShell{Program: "pwsh", Kind: domain.ShellPowerShell},
							Command:  "codex",
							LastUsed: now,
						},
					},
				},
				{
					ID:        "p2",
					Directory: projDir,
					LastUsed:  now,
					Sessions: []domain.Session{
						{
							ID:       "s3",
							Title:    "Sess 3",
							Provider: domain.ProviderPi,
							Shell:    domain.SavedShell{Program: "pwsh", Kind: domain.ShellPowerShell},
							Command:  "pi",
							LastUsed: now,
						},
					},
				},
			},
		},
	}
	if err := st.Save(seedDoc); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}

	srcPath := filepath.Join(srcDir, "project_sessions.json")
	srcJSON := fmt.Sprintf(`{"manual_order":false,"projects":[{"id":"imp-p1","host":"Local","directory":%q,`+
		`"pinned":false,"last_used":%d,"manual_order":false,"sessions":[{"id":"imp-s1","title":"Imported",`+
		`"provider":"Pi","shell":{"program":"pwsh","kind":"PowerShell"},"activation":"None","command":"pi",`+
		`"pinned":false,"last_used":%d}]}]}`, projDir, now.UnixMilli(), now.UnixMilli())
	if err := os.WriteFile(srcPath, []byte(srcJSON), 0o600); err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
	}
	origSHA, err := sha256FileHex(srcPath)
	if err != nil {
		if ownDir {
			_ = os.RemoveAll(dir)
		}
		return nil, err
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
		importDir:  importDir,
		srcPath:    srcPath,
		srcOrigSHA: origSHA,
		store:      st,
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
	case "toggle_proj_pin":
		if _, err := t.store.ToggleProjectPin(a.ProjectID); err != nil {
			return sessReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return sessReply{OK: true}, nil

	case "toggle_sess_pin":
		if _, err := t.store.ToggleSessionPin(a.ProjectID, a.SessionID); err != nil {
			return sessReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return sessReply{OK: true}, nil

	case "set_show_history":
		if _, err := t.store.SetShowHistory(a.Show); err != nil {
			return sessReply{OK: false, Error: sanitizeTrialError(t.dir, err.Error())}, nil
		}
		return sessReply{OK: true}, nil

	case "import_020":
		res, err := sessions.Import020(t.srcPath, t.importDir, sessions.ImportOptions{
			Force: a.Force,
			Now:   t.clock.Now,
		})
		curSHA, _ := sha256FileHex(t.srcPath)
		if err != nil {
			return sessReply{OK: false, Error: err.Error(), SourceShaUnchanged: curSHA == t.srcOrigSHA}, nil
		}
		return sessReply{OK: true, Skipped: res.Skipped, SourceShaUnchanged: curSHA == t.srcOrigSHA}, nil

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
	doc, loadErr := t.store.Load()
	var p1Pin, p2Pin, s1Pin bool
	if loadErr == nil {
		for _, p := range doc.Catalog.Projects {
			if p.ID == "p1" {
				p1Pin = p.Pinned
				for _, s := range p.Sessions {
					if s.ID == "s1" {
						s1Pin = s.Pinned
					}
				}
			}
			if p.ID == "p2" {
				p2Pin = p.Pinned
			}
		}
	}
	curSHA, _ := sha256FileHex(t.srcPath)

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
	loadErrStr := ""
	if loadErr != nil {
		loadErrStr = loadErr.Error()
	}
	return sessSnap{
		StoreLoadOk:             loadErr == nil,
		StoreLoadErr:            loadErrStr,
		P1Pinned:                p1Pin,
		P2Pinned:                p2Pin,
		S1Pinned:                s1Pin,
		ShowHistory:             doc.ShowHistory,
		SourceShaUnchanged:      curSHA == t.srcOrigSHA,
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
