package continuity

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
	"unicode"
	"unicode/utf8"

	"github.com/Rycen7822/NeoWarp/plugins/factory/model"
	"github.com/Rycen7822/NeoWarp/plugins/factory/store"
)

// Hard ceilings and default page/window budgets for per-run history.sqlite FTS5.
const (
	MaxHistoryBytes       = int64(128 * 1024 * 1024)
	HistoryPageSize       = int64(4096)
	MaxHistoryPages       = MaxHistoryBytes / HistoryPageSize
	DefaultMaxBatches     = 32
	DefaultMaxRecordChars = 16_000
	MaxTaskNotes          = 8
	MaxTaskNoteChars      = 750
	MaxTaskNoteSources    = 4
	MaxSearchLimit        = 8
	MaxExcerptChars       = 600
	DefaultReadPageChars  = 4_000
	MaxQueryChars         = 500
	MaxQueryTerms         = 32
)

// Sentinel errors returned by the per-run history continuity store.
var (
	ErrHistoryClosed    = errors.New("continuity: history store is closed")
	ErrHistorySizeLimit = errors.New("continuity: history.sqlite exceeds 128 MiB size cap")
	ErrNoteCapacity     = errors.New("continuity: task_note capacity reached (max 8 notes)")
	ErrNoteTooLong      = errors.New("continuity: task_note exceeds 750 characters")
	ErrTooManySources   = errors.New("continuity: task_note exceeds 4 source_ids")
	ErrSourceNotFound   = errors.New("continuity: history source not found")
	ErrInvalidHistory   = errors.New("continuity: invalid history argument")
)

// HistoryOptions configures one per-run isolated history.sqlite FTS5 archive.
type HistoryOptions struct {
	DataDir        string
	RunID          string
	DBPath         string
	MaxBytes       int64
	MaxBatches     int
	MaxRecordChars int
	BusyTimeoutMS  int
}

// HistoryRecord represents one compacted message archived into history.sqlite.
type HistoryRecord struct {
	SourceID    string `json:"source_id"`
	Role        string `json:"role"`
	Content     string `json:"content"`
	CreatedAtMS int64  `json:"created_at_ms,omitempty"`
}

// ArchiveResult summarizes one transactional batch archive into history.sqlite.
type ArchiveResult struct {
	BatchSeq       int64 `json:"batch_seq"`
	StoredCount    int   `json:"stored_count"`
	TruncatedCount int   `json:"truncated_count"`
	EvictedBatches int   `json:"evicted_batches"`
}

// TaskNoteRequest creates, updates, or deletes a named task note for a run.
type TaskNoteRequest struct {
	Key       string   `json:"key"`
	Content   string   `json:"content"`
	SourceIDs []string `json:"source_ids,omitempty"`
}

// TaskNoteRecord is one stored task note with validated source citations.
type TaskNoteRecord struct {
	Key         string   `json:"key"`
	Content     string   `json:"content"`
	SourceIDs   []string `json:"source_ids,omitempty"`
	UpdatedAtMS int64    `json:"updated_at_ms"`
}

// TaskNoteResult reports the outcome of a TaskNote mutation.
type TaskNoteResult struct {
	Action string         `json:"action"`
	Note   TaskNoteRecord `json:"note,omitzero"`
}

// HistorySearchRequest queries per-run archived history via EN word and CJK bigram FTS5.
type HistorySearchRequest struct {
	Query string `json:"query"`
	Role  string `json:"role,omitempty"`
	Order string `json:"order,omitempty"`
	Limit int    `json:"limit,omitempty"`
}

// HistorySearchHit returns one matched excerpt with exact half-open rune offsets.
type HistorySearchHit struct {
	SourceID     string `json:"source_id"`
	Role         string `json:"role"`
	Excerpt      string `json:"excerpt"`
	ExcerptStart int    `json:"excerpt_start"`
	ExcerptEnd   int    `json:"excerpt_end"`
	ExcerptMatch bool   `json:"excerpt_match"`
	Truncated    bool   `json:"truncated"`
	TotalChars   int    `json:"total_chars"`
	NextOffset   int    `json:"next_offset,omitempty"`
}

// HistoryReadRequest reads a paginated rune slice from an archived source record.
type HistoryReadRequest struct {
	SourceID string `json:"source_id"`
	Offset   int    `json:"offset,omitempty"`
	Limit    int    `json:"limit,omitempty"`
}

// HistoryReadResult returns one page of exact archived text and pagination metadata.
type HistoryReadResult struct {
	SourceID   string `json:"source_id"`
	Role       string `json:"role"`
	Content    string `json:"content"`
	Offset     int    `json:"offset"`
	EndOffset  int    `json:"end_offset"`
	TotalChars int    `json:"total_chars"`
	HasMore    bool   `json:"has_more"`
	NextOffset int    `json:"next_offset,omitempty"`
	Truncated  bool   `json:"truncated"`
}

// HistoryStore owns one per-run isolated history.sqlite FTS5 database with clean Close.
type HistoryStore struct {
	mu             sync.Mutex
	closed         bool
	runID          string
	path           string
	maxBytes       int64
	maxBatches     int
	maxRecordChars int
	db             *store.StandaloneDB
}

// HistoryDBPath returns the canonical isolated <dataDir>/factory/runs/<run_id>/history.sqlite path.
func HistoryDBPath(dataDir, runID string) (string, error) {
	dir := strings.TrimSpace(dataDir)
	id := strings.TrimSpace(runID)
	if dir == "" || id == "" {
		return "", fmt.Errorf("%w: dataDir and runID are required", ErrInvalidHistory)
	}
	if strings.ContainsAny(id, `/\:`+"\x00") || id == "." || id == ".." || strings.Contains(id, "..") {
		return "", fmt.Errorf("%w: unsafe runID %q", ErrInvalidHistory, runID)
	}
	cleanDir := filepath.Clean(dir)
	if strings.EqualFold(filepath.Base(cleanDir), "factory") {
		return filepath.Join(cleanDir, "runs", id, "history.sqlite"), nil
	}
	return filepath.Join(cleanDir, "factory", "runs", id, "history.sqlite"), nil
}

// OpenHistoryStore opens or creates a per-run history.sqlite FTS5 archive with <=128 MiB cap.
func OpenHistoryStore(ctx context.Context, opts HistoryOptions) (*HistoryStore, error) {
	dbPath := strings.TrimSpace(opts.DBPath)
	if dbPath == "" {
		var err error
		dbPath, err = HistoryDBPath(opts.DataDir, opts.RunID)
		if err != nil {
			return nil, err
		}
	}
	maxBytes := opts.MaxBytes
	if maxBytes <= 0 || maxBytes > MaxHistoryBytes {
		maxBytes = MaxHistoryBytes
	}
	maxPages := max(maxBytes/HistoryPageSize, 16)
	if maxPages > MaxHistoryPages {
		maxPages = MaxHistoryPages
	}
	maxBatches := opts.MaxBatches
	if maxBatches <= 0 {
		maxBatches = DefaultMaxBatches
	}
	maxRecChars := opts.MaxRecordChars
	if maxRecChars <= 0 {
		maxRecChars = DefaultMaxRecordChars
	}

	sdb, err := store.OpenStandaloneDB(ctx, dbPath, store.StandaloneOptions{
		WAL:           true,
		BusyTimeoutMS: opts.BusyTimeoutMS,
		MaxPageCount:  maxPages,
	})
	if err != nil {
		return nil, err
	}
	if err := initHistorySchema(ctx, sdb); err != nil {
		_ = sdb.Close()
		return nil, err
	}
	return &HistoryStore{
		runID:          strings.TrimSpace(opts.RunID),
		path:           sdb.Path(),
		maxBytes:       maxBytes,
		maxBatches:     maxBatches,
		maxRecordChars: maxRecChars,
		db:             sdb,
	}, nil
}

// Path returns the absolute path to this run's history.sqlite file.
func (h *HistoryStore) Path() string {
	return h.path
}

// Close truncates WAL and releases all OS file handles safely on Windows and POSIX.
func (h *HistoryStore) Close() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil
	}
	h.closed = true
	if h.db == nil {
		return nil
	}
	return h.db.Close()
}

// SizeBytes reports the current allocated SQLite file size in bytes.
func (h *HistoryStore) SizeBytes(ctx context.Context) (int64, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return 0, ErrHistoryClosed
	}
	return queryDBBytesLocked(ctx, h.db)
}

// ArchiveBatch transactionally stores compacted records, enforcing size and batch retention caps.
func (h *HistoryStore) ArchiveBatch(ctx context.Context, records []HistoryRecord) (ArchiveResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return ArchiveResult{}, ErrHistoryClosed
	}
	if len(records) == 0 {
		return ArchiveResult{}, nil
	}

	type prepared struct {
		sourceID  string
		role      string
		content   string
		tokens    string
		charCount int
		byteCount int64
		truncated int
		createdMS int64
	}
	items := make([]prepared, 0, len(records))
	var batchBytes int64
	truncCount := 0
	nowMS := model.NowMS()
	for _, r := range records {
		if strings.TrimSpace(r.Content) == "" {
			continue
		}
		sid := strings.TrimSpace(r.SourceID)
		if sid == "" {
			sid = model.NewUUIDv7()
		}
		role := normalizeRole(r.Role)
		content := r.Content
		runes := []rune(content)
		truncated := 0
		if len(runes) > h.maxRecordChars {
			content = string(runes[:h.maxRecordChars])
			runes = runes[:h.maxRecordChars]
			truncated = 1
			truncCount++
		}
		toks := strings.Join(TokenizeIndexText(content), " ")
		estBytes := int64(len(content) + len(toks)*2 + 256)
		batchBytes += estBytes
		created := r.CreatedAtMS
		if created <= 0 {
			created = nowMS
		}
		items = append(items, prepared{
			sourceID:  sid,
			role:      role,
			content:   content,
			tokens:    toks,
			charCount: len(runes),
			byteCount: estBytes,
			truncated: truncated,
			createdMS: created,
		})
	}
	if len(items) == 0 {
		return ArchiveResult{}, nil
	}
	if batchBytes > h.maxBytes {
		return ArchiveResult{}, ErrHistorySizeLimit
	}

	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return ArchiveResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	evicted, err := evictToFitLocked(ctx, tx, h.maxBytes, h.maxBatches, batchBytes)
	if err != nil {
		return ArchiveResult{}, err
	}
	res, err := tx.ExecContext(
		ctx,
		`INSERT INTO history_batches (created_at_ms, record_count) VALUES (?, ?)`,
		nowMS, len(items),
	)
	if err != nil {
		return ArchiveResult{}, mapSQLiteFullErr(err)
	}
	batchSeq, err := res.LastInsertId()
	if err != nil {
		return ArchiveResult{}, err
	}
	for _, it := range items {
		if _, err := tx.ExecContext(
			ctx,
			`DELETE FROM history_fts WHERE source_id = ?`,
			it.sourceID,
		); err != nil {
			return ArchiveResult{}, mapSQLiteFullErr(err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO history_sources (
			     source_id, batch_seq, role, content, char_count, byte_count, truncated, created_at_ms
			 ) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(source_id) DO UPDATE SET
			     batch_seq = excluded.batch_seq,
			     role = excluded.role,
			     content = excluded.content,
			     char_count = excluded.char_count,
			     byte_count = excluded.byte_count,
			     truncated = excluded.truncated,
			     created_at_ms = excluded.created_at_ms`,
			it.sourceID, batchSeq, it.role, it.content, it.charCount, it.byteCount, it.truncated, it.createdMS,
		); err != nil {
			return ArchiveResult{}, mapSQLiteFullErr(err)
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO history_fts (source_id, role, batch_seq, tokens) VALUES (?, ?, ?, ?)`,
			it.sourceID, it.role, batchSeq, it.tokens,
		); err != nil {
			return ArchiveResult{}, mapSQLiteFullErr(err)
		}
	}

	var storedTotal int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_count), 0) FROM history_sources`).Scan(&storedTotal); err != nil {
		return ArchiveResult{}, err
	}
	if storedTotal > h.maxBytes {
		return ArchiveResult{}, ErrHistorySizeLimit
	}
	if err := tx.Commit(); err != nil {
		return ArchiveResult{}, mapSQLiteFullErr(err)
	}
	committed = true

	if dbBytes, sizeErr := queryDBBytesLocked(ctx, h.db); sizeErr == nil && dbBytes > h.maxBytes {
		return ArchiveResult{}, ErrHistorySizeLimit
	}
	return ArchiveResult{
		BatchSeq:       batchSeq,
		StoredCount:    len(items),
		TruncatedCount: truncCount,
		EvictedBatches: evicted,
	}, nil
}

// TaskNote saves, replaces, or deletes a named note enforcing the 8-note, 750-char, 4-source caps.
func (h *HistoryStore) TaskNote(ctx context.Context, req TaskNoteRequest) (TaskNoteResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return TaskNoteResult{}, ErrHistoryClosed
	}
	key := strings.TrimSpace(req.Key)
	if key == "" || utf8.RuneCountInString(key) > 128 {
		return TaskNoteResult{}, fmt.Errorf("%w: invalid task_note key", ErrInvalidHistory)
	}
	content := strings.TrimSpace(req.Content)
	if content == "" {
		res, err := h.db.ExecContext(ctx, `DELETE FROM task_notes WHERE note_key = ?`, key)
		if err != nil {
			return TaskNoteResult{}, err
		}
		n, _ := res.RowsAffected()
		action := "noop"
		if n > 0 {
			action = "deleted"
		}
		return TaskNoteResult{Action: action, Note: TaskNoteRecord{Key: key}}, nil
	}
	if utf8.RuneCountInString(content) > MaxTaskNoteChars {
		return TaskNoteResult{}, ErrNoteTooLong
	}
	sources := dedupeNonEmpty(req.SourceIDs)
	if len(sources) > MaxTaskNoteSources {
		return TaskNoteResult{}, ErrTooManySources
	}

	tx, err := h.db.BeginTx(ctx, nil)
	if err != nil {
		return TaskNoteResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	for _, sid := range sources {
		var exists int
		qErr := tx.QueryRowContext(ctx, `SELECT 1 FROM history_sources WHERE source_id = ?`, sid).Scan(&exists)
		if errors.Is(qErr, sql.ErrNoRows) {
			return TaskNoteResult{}, fmt.Errorf("%w: %s", ErrSourceNotFound, sid)
		}
		if qErr != nil {
			return TaskNoteResult{}, qErr
		}
	}

	var alreadyExists int
	existsErr := tx.QueryRowContext(ctx, `SELECT 1 FROM task_notes WHERE note_key = ?`, key).Scan(&alreadyExists)
	isUpdate := existsErr == nil
	if existsErr != nil && !errors.Is(existsErr, sql.ErrNoRows) {
		return TaskNoteResult{}, existsErr
	}
	if !isUpdate {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_notes`).Scan(&count); err != nil {
			return TaskNoteResult{}, err
		}
		if count >= MaxTaskNotes {
			return TaskNoteResult{}, ErrNoteCapacity
		}
	}

	rawSources, err := json.Marshal(sources)
	if err != nil {
		return TaskNoteResult{}, err
	}
	nowMS := model.NowMS()
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO task_notes (note_key, content, source_ids_json, updated_at_ms)
		 VALUES (?, ?, ?, ?)
		 ON CONFLICT(note_key) DO UPDATE SET
		     content = excluded.content,
		     source_ids_json = excluded.source_ids_json,
		     updated_at_ms = excluded.updated_at_ms`,
		key, content, string(rawSources), nowMS,
	); err != nil {
		return TaskNoteResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return TaskNoteResult{}, err
	}
	committed = true

	action := "saved"
	if isUpdate {
		action = "replaced"
	}
	return TaskNoteResult{
		Action: action,
		Note: TaskNoteRecord{
			Key:         key,
			Content:     content,
			SourceIDs:   sources,
			UpdatedAtMS: nowMS,
		},
	}, nil
}

// ListTaskNotes returns all persisted task notes for this run ordered by last update.
func (h *HistoryStore) ListTaskNotes(ctx context.Context) ([]TaskNoteRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHistoryClosed
	}
	rows, err := h.db.QueryContext(
		ctx,
		`SELECT note_key, content, source_ids_json, updated_at_ms
		 FROM task_notes ORDER BY updated_at_ms DESC, note_key ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TaskNoteRecord
	for rows.Next() {
		var rec TaskNoteRecord
		var rawSrc string
		if err := rows.Scan(&rec.Key, &rec.Content, &rawSrc, &rec.UpdatedAtMS); err != nil {
			return nil, err
		}
		if rawSrc != "" && rawSrc != "[]" {
			_ = json.Unmarshal([]byte(rawSrc), &rec.SourceIDs)
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// HistorySearch searches archived history with EN word + CJK bigram FTS5 and exact rune offsets.
func (h *HistoryStore) HistorySearch(ctx context.Context, req HistorySearchRequest) ([]HistorySearchHit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, ErrHistoryClosed
	}
	rawQuery := strings.TrimSpace(req.Query)
	if rawQuery == "" {
		return nil, nil
	}
	if runes := []rune(rawQuery); len(runes) > MaxQueryChars {
		rawQuery = string(runes[:MaxQueryChars])
	}
	limit := req.Limit
	if limit <= 0 || limit > MaxSearchLimit {
		limit = MaxSearchLimit
	}
	roleFilter := ""
	if strings.TrimSpace(req.Role) != "" {
		roleFilter = normalizeRole(req.Role)
	}
	orderLatest := strings.EqualFold(strings.TrimSpace(req.Order), "latest")

	terms := TokenizeQueryTerms(rawQuery)
	if len(terms) == 0 {
		return nil, nil
	}
	singleHanOnly := len(terms) == 1 && isSingleCJK(terms[0])

	type candidate struct {
		sourceID  string
		role      string
		content   string
		truncated bool
	}
	var cands []candidate
	if singleHanOnly {
		like := "%" + escapeLikeQuery(terms[0]) + "%"
		orderClause := "ORDER BY char_count ASC, batch_seq DESC"
		if orderLatest {
			orderClause = "ORDER BY batch_seq DESC, created_at_ms DESC"
		}
		var rows *sql.Rows
		var err error
		if roleFilter != "" {
			rows, err = h.db.QueryContext(
				ctx,
				`SELECT source_id, role, content, truncated
				 FROM history_sources
				 WHERE role = ? AND content LIKE ? ESCAPE '\' `+orderClause+` LIMIT ?`,
				roleFilter, like, limit,
			)
		} else {
			rows, err = h.db.QueryContext(
				ctx,
				`SELECT source_id, role, content, truncated
				 FROM history_sources
				 WHERE content LIKE ? ESCAPE '\' `+orderClause+` LIMIT ?`,
				like, limit,
			)
		}
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c candidate
			var truncInt int
			if err := rows.Scan(&c.sourceID, &c.role, &c.content, &truncInt); err != nil {
				return nil, err
			}
			c.truncated = truncInt == 1
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	} else {
		matchExpr := buildFTSQuery(terms)
		orderClause := "ORDER BY bm25(history_fts), f.batch_seq DESC"
		if orderLatest {
			orderClause = "ORDER BY f.batch_seq DESC, s.created_at_ms DESC"
		}
		var rows *sql.Rows
		var err error
		if roleFilter != "" {
			rows, err = h.db.QueryContext(
				ctx,
				`SELECT s.source_id, s.role, s.content, s.truncated
				 FROM history_fts f
				 JOIN history_sources s ON s.source_id = f.source_id
				 WHERE f.role = ? AND history_fts MATCH ? `+orderClause+` LIMIT ?`,
				roleFilter, matchExpr, limit,
			)
		} else {
			rows, err = h.db.QueryContext(
				ctx,
				`SELECT s.source_id, s.role, s.content, s.truncated
				 FROM history_fts f
				 JOIN history_sources s ON s.source_id = f.source_id
				 WHERE history_fts MATCH ? `+orderClause+` LIMIT ?`,
				matchExpr, limit,
			)
		}
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		for rows.Next() {
			var c candidate
			var truncInt int
			if err := rows.Scan(&c.sourceID, &c.role, &c.content, &truncInt); err != nil {
				return nil, err
			}
			c.truncated = truncInt == 1
			cands = append(cands, c)
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}

	seen := make(map[string]struct{}, len(cands))
	hits := make([]HistorySearchHit, 0, len(cands))
	for _, c := range cands {
		if _, dup := seen[c.sourceID]; dup {
			continue
		}
		seen[c.sourceID] = struct{}{}
		excerpt, start, end, matched, totalChars := buildExcerpt(c.content, terms, MaxExcerptChars)
		nextOffset := 0
		if end < totalChars {
			nextOffset = end
		}
		hits = append(hits, HistorySearchHit{
			SourceID:     c.sourceID,
			Role:         c.role,
			Excerpt:      excerpt,
			ExcerptStart: start,
			ExcerptEnd:   end,
			ExcerptMatch: matched,
			Truncated:    c.truncated,
			TotalChars:   totalChars,
			NextOffset:   nextOffset,
		})
	}
	return hits, nil
}

// HistoryRead reads an exact archived source in 4,000-rune pages with next_offset metadata.
func (h *HistoryStore) HistoryRead(ctx context.Context, req HistoryReadRequest) (HistoryReadResult, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return HistoryReadResult{}, ErrHistoryClosed
	}
	sid := strings.TrimSpace(req.SourceID)
	if sid == "" {
		return HistoryReadResult{}, fmt.Errorf("%w: source_id is required", ErrInvalidHistory)
	}
	var role, content string
	var truncInt int
	err := h.db.QueryRowContext(
		ctx,
		`SELECT role, content, truncated FROM history_sources WHERE source_id = ?`,
		sid,
	).Scan(&role, &content, &truncInt)
	if errors.Is(err, sql.ErrNoRows) {
		return HistoryReadResult{}, fmt.Errorf("%w: %s", ErrSourceNotFound, sid)
	}
	if err != nil {
		return HistoryReadResult{}, err
	}

	runes := []rune(content)
	total := len(runes)
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		offset = total
	}
	limit := req.Limit
	if limit <= 0 {
		limit = DefaultReadPageChars
	}
	end := min(offset+limit, total)
	hasMore := end < total
	nextOffset := 0
	if hasMore {
		nextOffset = end
	}
	return HistoryReadResult{
		SourceID:   sid,
		Role:       role,
		Content:    string(runes[offset:end]),
		Offset:     offset,
		EndOffset:  end,
		TotalChars: total,
		HasMore:    hasMore,
		NextOffset: nextOffset,
		Truncated:  truncInt == 1,
	}, nil
}

// TokenizeIndexText emits lowercased English/alphanumeric words and overlapping CJK bigrams.
func TokenizeIndexText(text string) []string {
	var tokens []string
	var wordBuf []rune
	var cjkBuf []rune

	flushWord := func() {
		if len(wordBuf) == 0 {
			return
		}
		tokens = append(tokens, strings.ToLower(string(wordBuf)))
		wordBuf = wordBuf[:0]
	}
	flushCJK := func() {
		if len(cjkBuf) == 0 {
			return
		}
		if len(cjkBuf) == 1 {
			tokens = append(tokens, string(cjkBuf))
		} else {
			for i := 0; i < len(cjkBuf)-1; i++ {
				tokens = append(tokens, string(cjkBuf[i:i+2]))
			}
		}
		cjkBuf = cjkBuf[:0]
	}

	for _, r := range text {
		switch {
		case isCJKRune(r):
			flushWord()
			cjkBuf = append(cjkBuf, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			wordBuf = append(wordBuf, r)
		default:
			flushWord()
			flushCJK()
		}
	}
	flushWord()
	flushCJK()
	return tokens
}

// TokenizeQueryTerms extracts up to 32 deduplicated EN words and CJK bigrams from query.
func TokenizeQueryTerms(query string) []string {
	raw := TokenizeIndexText(query)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, min(len(raw), MaxQueryTerms))
	for _, tok := range raw {
		if _, dup := seen[tok]; dup {
			continue
		}
		seen[tok] = struct{}{}
		out = append(out, tok)
		if len(out) >= MaxQueryTerms {
			break
		}
	}
	return out
}

func initHistorySchema(ctx context.Context, db *store.StandaloneDB) error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS history_batches (
		     batch_seq INTEGER PRIMARY KEY AUTOINCREMENT,
		     created_at_ms INTEGER NOT NULL,
		     record_count INTEGER NOT NULL DEFAULT 0
		 );`,
		`CREATE TABLE IF NOT EXISTS history_sources (
		     source_id TEXT PRIMARY KEY,
		     batch_seq INTEGER NOT NULL,
		     role TEXT NOT NULL,
		     content TEXT NOT NULL,
		     char_count INTEGER NOT NULL,
		     byte_count INTEGER NOT NULL,
		     truncated INTEGER NOT NULL DEFAULT 0,
		     created_at_ms INTEGER NOT NULL
		 );`,
		`CREATE INDEX IF NOT EXISTS idx_history_sources_batch
		 ON history_sources(batch_seq DESC, created_at_ms DESC);`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS history_fts USING fts5(
		     source_id UNINDEXED,
		     role UNINDEXED,
		     batch_seq UNINDEXED,
		     tokens,
		     tokenize = 'unicode61 remove_diacritics 0'
		 );`,
		`CREATE TABLE IF NOT EXISTS task_notes (
		     note_key TEXT PRIMARY KEY,
		     content TEXT NOT NULL,
		     source_ids_json TEXT NOT NULL DEFAULT '[]',
		     updated_at_ms INTEGER NOT NULL
		 );`,
	}
	for _, q := range stmts {
		if _, err := db.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("init history.sqlite schema: %w", err)
		}
	}
	return nil
}

func evictToFitLocked(
	ctx context.Context,
	tx *sql.Tx,
	maxBytes int64,
	maxBatches int,
	incomingBytes int64,
) (int, error) {
	evicted := 0
	for {
		var curBytes int64
		var batchCount int
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(byte_count), 0) FROM history_sources`).Scan(&curBytes); err != nil {
			return evicted, err
		}
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM history_batches`).Scan(&batchCount); err != nil {
			return evicted, err
		}
		if curBytes+incomingBytes <= maxBytes && batchCount < maxBatches {
			return evicted, nil
		}
		var oldestSeq int64
		err := tx.QueryRowContext(ctx, `SELECT batch_seq FROM history_batches ORDER BY batch_seq ASC LIMIT 1`).Scan(&oldestSeq)
		if errors.Is(err, sql.ErrNoRows) {
			if incomingBytes > maxBytes {
				return evicted, ErrHistorySizeLimit
			}
			return evicted, nil
		}
		if err != nil {
			return evicted, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history_fts WHERE batch_seq = ?`, oldestSeq); err != nil {
			return evicted, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history_sources WHERE batch_seq = ?`, oldestSeq); err != nil {
			return evicted, err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM history_batches WHERE batch_seq = ?`, oldestSeq); err != nil {
			return evicted, err
		}
		evicted++
	}
}

func queryDBBytesLocked(ctx context.Context, db *store.StandaloneDB) (int64, error) {
	var pageCount, pageSize int64
	if err := db.QueryRowContext(ctx, "PRAGMA page_count;").Scan(&pageCount); err != nil {
		return 0, err
	}
	if err := db.QueryRowContext(ctx, "PRAGMA page_size;").Scan(&pageSize); err != nil {
		return 0, err
	}
	logical := pageCount * pageSize
	if info, err := os.Stat(db.Path()); err == nil && info.Size() > logical {
		return info.Size(), nil
	}
	return logical, nil
}

func mapSQLiteFullErr(err error) error {
	if err == nil {
		return nil
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "database or disk is full") || strings.Contains(msg, "sqlite_full") {
		return fmt.Errorf("%w: %v", ErrHistorySizeLimit, err)
	}
	return err
}

func buildFTSQuery(terms []string) string {
	parts := make([]string, 0, len(terms))
	for _, t := range terms {
		escaped := strings.ReplaceAll(t, `"`, `""`)
		parts = append(parts, `"`+escaped+`"`)
	}
	return strings.Join(parts, " OR ")
}

func buildExcerpt(content string, terms []string, maxChars int) (excerpt string, start, end int, matched bool, total int) {
	runes := []rune(content)
	total = len(runes)
	if total == 0 {
		return "", 0, 0, false, 0
	}
	lowerRunes := make([]rune, total)
	for i, r := range runes {
		lowerRunes[i] = unicode.ToLower(r)
	}

	bestStart := -1
	bestLen := 0
	for _, term := range terms {
		tRunes := []rune(strings.ToLower(term))
		if len(tRunes) == 0 || len(tRunes) > maxChars {
			continue
		}
		isASCIIWord := !isCJKRune(tRunes[0])
		pos := findTermIndex(lowerRunes, tRunes, isASCIIWord)
		if pos < 0 {
			continue
		}
		if bestStart < 0 || pos < bestStart || (pos == bestStart && len(tRunes) < bestLen) {
			bestStart = pos
			bestLen = len(tRunes)
		}
	}

	if bestStart < 0 {
		end = min(maxChars, total)
		return string(runes[0:end]), 0, end, false, total
	}

	if total <= maxChars {
		return string(runes), 0, total, true, total
	}
	extra := maxChars - bestLen
	start = bestStart - extra/2
	if start < 0 {
		start = 0
	}
	end = start + maxChars
	if end > total {
		end = total
		start = max(0, end-maxChars)
	}
	return string(runes[start:end]), start, end, true, total
}

func findTermIndex(haystack, needle []rune, wordBoundary bool) int {
	nLen := len(needle)
	if nLen == 0 || nLen > len(haystack) {
		return -1
	}
	for i := 0; i <= len(haystack)-nLen; i++ {
		if !slices.Equal(haystack[i:i+nLen], needle) {
			continue
		}
		if wordBoundary {
			if i > 0 && isLatinWordRune(haystack[i-1]) {
				continue
			}
			if i+nLen < len(haystack) && isLatinWordRune(haystack[i+nLen]) {
				continue
			}
		}
		return i
	}
	return -1
}

func isLatinWordRune(r rune) bool {
	return !isCJKRune(r) && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

func isCJKRune(r rune) bool {
	return unicode.In(r, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul)
}

func isSingleCJK(s string) bool {
	runes := []rune(s)
	return len(runes) == 1 && isCJKRune(runes[0])
}

func normalizeRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user", "human":
		return "user"
	case "assistant", "ai", "model":
		return "assistant"
	case "tool", "tool_result":
		return "tool"
	default:
		return strings.ToLower(strings.TrimSpace(role))
	}
}

func dedupeNonEmpty(in []string) []string {
	var out []string
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		v := strings.TrimSpace(s)
		if v == "" {
			continue
		}
		if _, dup := seen[v]; dup {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}

func escapeLikeQuery(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `%`, `\%`)
	return strings.ReplaceAll(s, `_`, `\_`)
}
