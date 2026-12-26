package home

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// BoardsFileName is the atomic JSON store for global pinned Right Sidebar boards.
	BoardsFileName = "boards.json"

	boardsSchemaVersion = 1
)

var (
	// ErrBoardNotFound indicates no pinned board exists with the requested ID.
	ErrBoardNotFound = errors.New("bots/home: board not found")
	// ErrBoardRevisionConflict indicates an expected revision conflicted with stored board state.
	ErrBoardRevisionConflict = errors.New("bots/home: board revision conflict")
	// ErrBoardOwnerLocked indicates another session attempted to modify a board owned by an active session.
	ErrBoardOwnerLocked = errors.New("bots/home: board is owned by another active session")
)

// BoardRecord represents a long-lived pinned OpenUI board stored in <dataDir>/boards.json.
type BoardRecord struct {
	ID             string         `json:"id"`
	Title          string         `json:"title"`
	Subtitle       string         `json:"subtitle,omitempty"`
	BotID          string         `json:"bot_id,omitempty"`
	OwnerSessionID string         `json:"owner_session_id,omitempty"`
	SourceCanvasID string         `json:"source_canvas_id,omitempty"`
	TemplateID     string         `json:"template_id,omitempty"`
	OpenUISource   string         `json:"openui_source"`
	Revision       int64          `json:"revision"`
	State          map[string]any `json:"state,omitempty"`
	Feeds          []FeedSpec     `json:"feeds,omitempty"`
	Collapsed      bool           `json:"collapsed,omitempty"`
	Order          int            `json:"order"`
	UpdatedAt      string         `json:"updated_at"`
}

type storedBoardRecord struct {
	BoardRecord
	FieldRevs map[string]int64 `json:"field_revs"`
}

type boardsStoreDoc struct {
	Version int                 `json:"version"`
	Boards  []storedBoardRecord `json:"boards"`
}

// LoadBoards reads all pinned boards from <dataDir>/boards.json sorted by Order ascending,
// then UpdatedAt descending, then ID ascending.
func LoadBoards(dataDir string) ([]BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return nil, err
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	sortStoredBoards(records)
	out := make([]BoardRecord, len(records))
	for i := range records {
		out[i] = cloneBoardRecord(records[i].BoardRecord)
	}
	return out, nil
}

// GetBoard loads one pinned board by ID from <dataDir>/boards.json with its statement names.
func GetBoard(dataDir, id string) (BoardRecord, []string, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, nil, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return BoardRecord{}, nil, ErrBoardNotFound
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, nil, err
	}
	if idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID }); idx >= 0 {
		cloned := cloneBoardRecord(records[idx].BoardRecord)
		return cloned, openuilang.StatementNames(cloned.OpenUISource), nil
	}
	return BoardRecord{}, nil, fmt.Errorf("%w: %s", ErrBoardNotFound, targetID)
}

// PinBoard validates OpenUISource root and atomically creates or updates a board in <dataDir>/boards.json,
// monotonically advancing Revision and tracking per-field revisions for conflict-safe edits.
func PinBoard(dataDir string, rec BoardRecord) (BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, err
	}
	rec.ID = strings.TrimSpace(rec.ID)
	if rec.ID != "" {
		if err := validateSurfaceID(rec.ID); err != nil {
			return BoardRecord{}, fmt.Errorf("bots/home: invalid board id: %w", err)
		}
	}
	if !openuilang.HasRoot(rec.OpenUISource) {
		return BoardRecord{}, fmt.Errorf("%w: %v", ErrInvalidCanvasPatch, openuilang.ErrMissingRoot)
	}
	normState, err := normalizeWidgetState(rec.State)
	if err != nil {
		return BoardRecord{}, fmt.Errorf("bots/home: normalize board state: %w", err)
	}

	replaceFeeds := rec.Feeds != nil
	rec.Title = strings.TrimSpace(rec.Title)
	rec.Subtitle = strings.TrimSpace(rec.Subtitle)
	rec.BotID = strings.TrimSpace(rec.BotID)
	rec.OwnerSessionID = strings.TrimSpace(rec.OwnerSessionID)
	rec.SourceCanvasID = strings.TrimSpace(rec.SourceCanvasID)
	rec.TemplateID = strings.TrimSpace(rec.TemplateID)
	rec.State = normState
	rec.Feeds = CloneFeedSpecs(rec.Feeds)
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, err
	}

	idx := -1
	if rec.ID != "" {
		idx = slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == rec.ID })
	}
	if idx >= 0 {
		existing := records[idx]
		nextRev := existing.Revision + 1
		if nextRev < 1 {
			nextRev = 1
		}
		rec.Revision = nextRev
		if rec.Title == "" {
			rec.Title = existing.Title
		}
		if rec.Subtitle == "" {
			rec.Subtitle = existing.Subtitle
		}
		if rec.BotID == "" {
			rec.BotID = existing.BotID
		}
		if rec.OwnerSessionID == "" {
			rec.OwnerSessionID = existing.OwnerSessionID
		}
		if rec.SourceCanvasID == "" {
			rec.SourceCanvasID = existing.SourceCanvasID
		}
		if rec.TemplateID == "" {
			rec.TemplateID = existing.TemplateID
		}
		if rec.State == nil {
			rec.State = existing.State
		}
		if !replaceFeeds {
			rec.Feeds = CloneFeedSpecs(existing.Feeds)
		}
		for i := range rec.Feeds {
			rec.Feeds[i].OwnerSessionID = rec.OwnerSessionID
		}
		if rec.Order == 0 {
			rec.Order = existing.Order
		}
		if !rec.Collapsed {
			rec.Collapsed = existing.Collapsed
		}
		fieldRevs := mergeUpsertFieldRevs(existing.State, existing.FieldRevs, existing.Revision, rec.State, nextRev)
		records[idx] = storedBoardRecord{
			BoardRecord: cloneBoardRecord(rec),
			FieldRevs:   fieldRevs,
		}
	} else {
		if rec.ID == "" {
			rec.ID = newShortID("board")
		}
		for i := range rec.Feeds {
			rec.Feeds[i].OwnerSessionID = rec.OwnerSessionID
		}
		rec.Revision = 1
		fieldRevs := make(map[string]int64, len(rec.State))
		for k := range rec.State {
			fieldRevs[k] = rec.Revision
		}
		records = append(records, storedBoardRecord{
			BoardRecord: cloneBoardRecord(rec),
			FieldRevs:   fieldRevs,
		})
	}

	sortStoredBoards(records)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return BoardRecord{}, err
	}
	return cloneBoardRecord(rec), nil
}

// PatchBoard fail-closed merges patchSource into an existing board, checks expectedRev when > 0,
// bumps Revision, and persists atomically to <dataDir>/boards.json.
func PatchBoard(dataDir, id, patchSource, title string, expectedRev int64) (BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return BoardRecord{}, ErrBoardNotFound
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return BoardRecord{}, fmt.Errorf("%w: %s", ErrBoardNotFound, targetID)
	}

	cur := records[idx]
	if expectedRev < 0 || (expectedRev > 0 && expectedRev != cur.Revision) {
		return BoardRecord{}, fmt.Errorf(
			"%w: board %q expected rev %d, current rev %d",
			ErrBoardRevisionConflict, targetID, expectedRev, cur.Revision,
		)
	}
	merged, _, err := openuilang.MergePatchChecked(cur.OpenUISource, patchSource)
	if err != nil {
		return BoardRecord{}, fmt.Errorf("%w: %v", ErrInvalidCanvasPatch, err)
	}
	cur.OpenUISource = merged
	if t := strings.TrimSpace(title); t != "" {
		cur.Title = t
	}
	cur.Revision++
	if cur.Revision < 1 {
		cur.Revision = 1
	}
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cur

	sortStoredBoards(records)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return BoardRecord{}, err
	}
	return cloneBoardRecord(cur.BoardRecord), nil
}

// ApplyBoardEdit updates one state field with per-field optimistic concurrency matching ApplyWidgetEdit.
func ApplyBoardEdit(dataDir, boardID, fieldKey string, value any, expectedRev int64) (BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, err
	}
	targetID := strings.TrimSpace(boardID)
	key := strings.TrimSpace(fieldKey)
	if targetID == "" {
		return BoardRecord{}, ErrBoardNotFound
	}
	if key == "" {
		return BoardRecord{}, ErrInvalidWidgetField
	}
	normVal, err := normalizeJSONValue(value)
	if err != nil {
		return BoardRecord{}, fmt.Errorf("bots/home: normalize board field value: %w", err)
	}

	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return BoardRecord{}, fmt.Errorf("%w: %s", ErrBoardNotFound, targetID)
	}

	cur := records[idx]
	if expectedRev <= 0 || expectedRev > cur.Revision {
		return BoardRecord{}, fmt.Errorf(
			"%w: board %q expected rev %d, current rev %d",
			ErrBoardRevisionConflict, targetID, expectedRev, cur.Revision,
		)
	}
	if expectedRev < cur.Revision {
		if cur.FieldRevs == nil {
			return BoardRecord{}, fmt.Errorf(
				"%w: board %q lacks field revision history (expected rev %d, current rev %d)",
				ErrBoardRevisionConflict, targetID, expectedRev, cur.Revision,
			)
		}
		if fieldRev := cur.FieldRevs[key]; fieldRev > expectedRev {
			return BoardRecord{}, fmt.Errorf(
				"%w: board %q field %q modified at rev %d (expected %d)",
				ErrBoardRevisionConflict, targetID, key, fieldRev, expectedRev,
			)
		}
	}

	if cur.State == nil {
		cur.State = make(map[string]any)
	}
	if cur.FieldRevs == nil {
		cur.FieldRevs = make(map[string]int64, len(cur.State)+1)
		for k := range cur.State {
			cur.FieldRevs[k] = cur.Revision
		}
	}
	cur.State[key] = normVal
	cur.Revision++
	cur.FieldRevs[key] = cur.Revision
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cur

	sortStoredBoards(records)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return BoardRecord{}, err
	}
	return cloneBoardRecord(cur.BoardRecord), nil
}

// UpdateBoardMeta updates presentation metadata (title, collapsed, order) atomically
// without altering per-field state revision history.
func UpdateBoardMeta(dataDir, id string, title *string, collapsed *bool, order *int) (BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return BoardRecord{}, ErrBoardNotFound
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return BoardRecord{}, fmt.Errorf("%w: %s", ErrBoardNotFound, targetID)
	}

	cur := records[idx]
	if title != nil {
		if t := strings.TrimSpace(*title); t != "" {
			cur.Title = t
		}
	}
	if collapsed != nil {
		cur.Collapsed = *collapsed
	}
	if order != nil {
		cur.Order = *order
	}
	cur.Revision++
	if cur.Revision < 1 {
		cur.Revision = 1
	}
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cur

	sortStoredBoards(records)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return BoardRecord{}, err
	}
	return cloneBoardRecord(cur.BoardRecord), nil
}

// ClaimBoard transfers OwnerSessionID on a pinned board atomically.
func ClaimBoard(dataDir, id, newOwnerSessionID string) (BoardRecord, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return BoardRecord{}, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return BoardRecord{}, ErrBoardNotFound
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return BoardRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return BoardRecord{}, fmt.Errorf("%w: %s", ErrBoardNotFound, targetID)
	}
	cur := records[idx]
	cur.OwnerSessionID = strings.TrimSpace(newOwnerSessionID)
	for i := range cur.Feeds {
		cur.Feeds[i].OwnerSessionID = cur.OwnerSessionID
	}
	cur.Revision++
	if cur.Revision < 1 {
		cur.Revision = 1
	}
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cur
	sortStoredBoards(records)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return BoardRecord{}, err
	}
	return cloneBoardRecord(cur.BoardRecord), nil
}

// UnpinBoard atomically removes a pinned board by ID from <dataDir>/boards.json.
func UnpinBoard(dataDir, id string) (bool, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return false, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return false, nil
	}
	path := filepath.Join(dataDir, BoardsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredBoardsUnlocked(path)
	if err != nil {
		return false, err
	}
	idx := slices.IndexFunc(records, func(r storedBoardRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return false, nil
	}
	records = append(records[:idx], records[idx+1:]...)
	if err := saveStoredBoardsUnlocked(dataDir, path, records); err != nil {
		return false, err
	}
	return true, nil
}

func loadStoredBoardsUnlocked(path string) ([]storedBoardRecord, error) {
	return readJSONStore(path, BoardsFileName, func(doc boardsStoreDoc) []storedBoardRecord {
		return doc.Boards
	})
}

func saveStoredBoardsUnlocked(dataDir, path string, records []storedBoardRecord) error {
	if records == nil {
		records = []storedBoardRecord{}
	}
	return writeJSONStore(dataDir, path, boardsStoreDoc{
		Version: boardsSchemaVersion,
		Boards:  records,
	})
}

func sortStoredBoards(records []storedBoardRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].Order != records[j].Order {
			return records[i].Order < records[j].Order
		}
		if cmp := compareTimestampDesc(records[i].UpdatedAt, records[j].UpdatedAt); cmp != 0 {
			return cmp < 0
		}
		return records[i].ID < records[j].ID
	})
}

func cloneBoardRecord(rec BoardRecord) BoardRecord {
	rec.Feeds = CloneFeedSpecs(rec.Feeds)
	if len(rec.State) == 0 {
		rec.State = nil
		return rec
	}
	if cloned, err := normalizeWidgetState(rec.State); err == nil {
		rec.State = cloned
	}
	return rec
}
