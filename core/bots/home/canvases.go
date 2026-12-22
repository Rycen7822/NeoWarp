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
	// CanvasesFileName is the atomic JSON store for a bot's live OpenUI canvases.
	CanvasesFileName = "canvases.json"
	// MaxCanvasHistory bounds the number of undo snapshots retained per canvas.
	MaxCanvasHistory = 10

	canvasesSchemaVersion = 1
)

var (
	// ErrCanvasNotFound indicates no canvas exists with the requested ID.
	ErrCanvasNotFound = errors.New("bots/home: canvas not found")
	// ErrCanvasRevisionConflict indicates an expected revision did not match the stored revision.
	ErrCanvasRevisionConflict = errors.New("bots/home: canvas revision conflict")
	// ErrInvalidCanvasPatch indicates a canvas source or patch failed OpenUI validation.
	ErrInvalidCanvasPatch = errors.New("bots/home: invalid canvas patch")
	// ErrCanvasNoUndo indicates the canvas has no prior snapshot available to restore.
	ErrCanvasNoUndo = errors.New("bots/home: canvas has no undo history")
)

// CanvasSnapshot captures one historical OpenUI revision for bounded undo.
type CanvasSnapshot struct {
	Revision     int64  `json:"revision"`
	OpenUISource string `json:"openui_source"`
	UpdatedAt    string `json:"updated_at"`
}

// CanvasRecord represents a disk-backed live OpenUI workbench persisted in <botHome>/canvases.json.
type CanvasRecord struct {
	ID           string           `json:"id"`
	BotID        string           `json:"bot_id,omitempty"`
	SessionID    string           `json:"session_id,omitempty"`
	Title        string           `json:"title"`
	Subtitle     string           `json:"subtitle,omitempty"`
	TemplateID   string           `json:"template_id,omitempty"`
	BoardID      string           `json:"board_id,omitempty"`
	OpenUISource string           `json:"openui_source"`
	Revision     int64            `json:"revision"`
	State        map[string]any   `json:"state,omitempty"`
	History      []CanvasSnapshot `json:"history,omitempty"`
	UpdatedAt    string           `json:"updated_at"`
}

// CanvasSummary exposes compact canvas metadata and parsed statement names without full OpenUISource.
type CanvasSummary struct {
	ID             string   `json:"id"`
	BotID          string   `json:"bot_id,omitempty"`
	SessionID      string   `json:"session_id,omitempty"`
	Title          string   `json:"title"`
	Subtitle       string   `json:"subtitle,omitempty"`
	TemplateID     string   `json:"template_id,omitempty"`
	BoardID        string   `json:"board_id,omitempty"`
	Revision       int64    `json:"revision"`
	StatementNames []string `json:"statement_names,omitempty"`
	CanUndo        bool     `json:"can_undo"`
	UpdatedAt      string   `json:"updated_at"`
}

type canvasesStoreDoc struct {
	Version  int            `json:"version"`
	Canvases []CanvasRecord `json:"canvases"`
}

// LoadCanvases reads all persisted canvases from <homeDir>/canvases.json in deterministic order.
func LoadCanvases(homeDir string) ([]CanvasRecord, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return nil, err
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	sortCanvasRecords(records)
	out := make([]CanvasRecord, len(records))
	for i := range records {
		out[i] = cloneCanvasRecord(records[i])
	}
	return out, nil
}

// ListCanvases returns compact metadata summaries for all canvases stored in <homeDir>/canvases.json.
func ListCanvases(homeDir string) ([]CanvasSummary, error) {
	records, err := LoadCanvases(homeDir)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	out := make([]CanvasSummary, len(records))
	for i, rec := range records {
		out[i] = CanvasSummary{
			ID:             rec.ID,
			BotID:          rec.BotID,
			SessionID:      rec.SessionID,
			Title:          rec.Title,
			Subtitle:       rec.Subtitle,
			TemplateID:     rec.TemplateID,
			BoardID:        rec.BoardID,
			Revision:       rec.Revision,
			StatementNames: openuilang.StatementNames(rec.OpenUISource),
			CanUndo:        len(rec.History) > 0,
			UpdatedAt:      rec.UpdatedAt,
		}
	}
	return out, nil
}

// GetCanvas loads one canvas by ID from <homeDir>/canvases.json along with its statement names.
func GetCanvas(homeDir, id string) (CanvasRecord, []string, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return CanvasRecord{}, nil, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return CanvasRecord{}, nil, ErrCanvasNotFound
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return CanvasRecord{}, nil, err
	}
	if idx := slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == targetID }); idx >= 0 {
		cloned := cloneCanvasRecord(records[idx])
		return cloned, openuilang.StatementNames(cloned.OpenUISource), nil
	}
	return CanvasRecord{}, nil, fmt.Errorf("%w: %s", ErrCanvasNotFound, targetID)
}

// CreateCanvas validates and atomically creates or updates a canvas in <homeDir>/canvases.json,
// optionally applying patchSource before verifying root and appending prior revisions to History.
func CreateCanvas(homeDir string, rec CanvasRecord, patchSource string) (CanvasRecord, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return CanvasRecord{}, err
	}
	rec.ID = strings.TrimSpace(rec.ID)
	if rec.ID != "" {
		if err := validateSurfaceID(rec.ID); err != nil {
			return CanvasRecord{}, fmt.Errorf("bots/home: invalid canvas id: %w", err)
		}
	}
	if strings.TrimSpace(patchSource) != "" {
		merged, _, err := openuilang.MergePatchChecked(rec.OpenUISource, patchSource)
		if err != nil {
			return CanvasRecord{}, fmt.Errorf("%w: %v", ErrInvalidCanvasPatch, err)
		}
		rec.OpenUISource = merged
	}
	if !openuilang.HasRoot(rec.OpenUISource) {
		return CanvasRecord{}, fmt.Errorf("%w: %v", ErrInvalidCanvasPatch, openuilang.ErrMissingRoot)
	}

	normState, err := normalizeWidgetState(rec.State)
	if err != nil {
		return CanvasRecord{}, fmt.Errorf("bots/home: normalize canvas state: %w", err)
	}
	rec.BotID = strings.TrimSpace(rec.BotID)
	rec.SessionID = strings.TrimSpace(rec.SessionID)
	rec.Title = strings.TrimSpace(rec.Title)
	rec.Subtitle = strings.TrimSpace(rec.Subtitle)
	rec.TemplateID = strings.TrimSpace(rec.TemplateID)
	rec.BoardID = strings.TrimSpace(rec.BoardID)
	rec.State = normState
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return CanvasRecord{}, err
	}

	idx := -1
	if rec.ID != "" {
		idx = slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == rec.ID })
	}
	if idx >= 0 {
		existing := records[idx]
		snap := CanvasSnapshot{
			Revision:     existing.Revision,
			OpenUISource: existing.OpenUISource,
			UpdatedAt:    existing.UpdatedAt,
		}
		rec.History = appendCanvasSnapshot(existing.History, snap)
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
		if rec.SessionID == "" {
			rec.SessionID = existing.SessionID
		}
		if rec.TemplateID == "" {
			rec.TemplateID = existing.TemplateID
		}
		if rec.BoardID == "" {
			rec.BoardID = existing.BoardID
		}
		if rec.State == nil {
			rec.State = existing.State
		}
		records[idx] = cloneCanvasRecord(rec)
	} else {
		if rec.ID == "" {
			rec.ID = newShortID("canvas")
		}
		rec.Revision = 1
		rec.History = trimCanvasHistory(rec.History)
		records = append(records, cloneCanvasRecord(rec))
	}

	sortCanvasRecords(records)
	if err := saveCanvasesUnlocked(homeDir, path, records); err != nil {
		return CanvasRecord{}, err
	}
	return cloneCanvasRecord(rec), nil
}

// PatchCanvas fail-closed merges patchSource into an existing canvas, checks expectedRev when > 0,
// pushes the prior snapshot onto History, increments Revision, and writes atomically.
func PatchCanvas(homeDir, id, patchSource, title string, expectedRev int64) (CanvasRecord, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return CanvasRecord{}, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return CanvasRecord{}, ErrCanvasNotFound
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return CanvasRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return CanvasRecord{}, fmt.Errorf("%w: %s", ErrCanvasNotFound, targetID)
	}

	cur := records[idx]
	if expectedRev < 0 || (expectedRev > 0 && expectedRev != cur.Revision) {
		return CanvasRecord{}, fmt.Errorf(
			"%w: canvas %q expected rev %d, current rev %d",
			ErrCanvasRevisionConflict, targetID, expectedRev, cur.Revision,
		)
	}
	merged, _, err := openuilang.MergePatchChecked(cur.OpenUISource, patchSource)
	if err != nil {
		return CanvasRecord{}, fmt.Errorf("%w: %v", ErrInvalidCanvasPatch, err)
	}

	cur.History = appendCanvasSnapshot(cur.History, CanvasSnapshot{
		Revision:     cur.Revision,
		OpenUISource: cur.OpenUISource,
		UpdatedAt:    cur.UpdatedAt,
	})
	cur.OpenUISource = merged
	if t := strings.TrimSpace(title); t != "" {
		cur.Title = t
	}
	cur.Revision++
	if cur.Revision < 1 {
		cur.Revision = 1
	}
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cloneCanvasRecord(cur)

	sortCanvasRecords(records)
	if err := saveCanvasesUnlocked(homeDir, path, records); err != nil {
		return CanvasRecord{}, err
	}
	return cloneCanvasRecord(cur), nil
}

// UndoCanvas pops the latest historical snapshot for id, increments Revision, and persists atomically.
func UndoCanvas(homeDir, id string) (CanvasRecord, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return CanvasRecord{}, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return CanvasRecord{}, ErrCanvasNotFound
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return CanvasRecord{}, err
	}
	idx := slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return CanvasRecord{}, fmt.Errorf("%w: %s", ErrCanvasNotFound, targetID)
	}

	cur := records[idx]
	if len(cur.History) == 0 {
		return CanvasRecord{}, fmt.Errorf("%w: %s", ErrCanvasNoUndo, targetID)
	}
	last := cur.History[len(cur.History)-1]
	cur.History = cur.History[:len(cur.History)-1]
	if len(cur.History) == 0 {
		cur.History = nil
	}
	cur.OpenUISource = last.OpenUISource
	cur.Revision++
	if cur.Revision < 1 {
		cur.Revision = 1
	}
	cur.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	records[idx] = cloneCanvasRecord(cur)

	sortCanvasRecords(records)
	if err := saveCanvasesUnlocked(homeDir, path, records); err != nil {
		return CanvasRecord{}, err
	}
	return cloneCanvasRecord(cur), nil
}

// SetCanvasBoardID atomically updates BoardID on an existing canvas in <homeDir>/canvases.json
// without modifying OpenUISource, Revision, History, or State.
func SetCanvasBoardID(homeDir, canvasID, boardID string) error {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return err
	}
	targetID := strings.TrimSpace(canvasID)
	if targetID == "" {
		return ErrCanvasNotFound
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return err
	}
	idx := slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return fmt.Errorf("%w: %s", ErrCanvasNotFound, targetID)
	}
	cleanBoardID := strings.TrimSpace(boardID)
	if records[idx].BoardID == cleanBoardID {
		return nil
	}
	records[idx].BoardID = cleanBoardID
	return saveCanvasesUnlocked(homeDir, path, records)
}

// DeleteCanvas atomically removes a canvas by ID from <homeDir>/canvases.json.
func DeleteCanvas(homeDir, id string) (bool, error) {
	if err := requireDir(homeDir, "home directory"); err != nil {
		return false, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return false, nil
	}
	path := filepath.Join(homeDir, CanvasesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadCanvasesUnlocked(path)
	if err != nil {
		return false, err
	}
	idx := slices.IndexFunc(records, func(r CanvasRecord) bool { return r.ID == targetID })
	if idx < 0 {
		return false, nil
	}
	records = append(records[:idx], records[idx+1:]...)
	if err := saveCanvasesUnlocked(homeDir, path, records); err != nil {
		return false, err
	}
	return true, nil
}

func loadCanvasesUnlocked(path string) ([]CanvasRecord, error) {
	return readJSONStore(path, CanvasesFileName, func(doc canvasesStoreDoc) []CanvasRecord {
		return doc.Canvases
	})
}

func saveCanvasesUnlocked(homeDir, path string, records []CanvasRecord) error {
	if records == nil {
		records = []CanvasRecord{}
	}
	return writeJSONStore(homeDir, path, canvasesStoreDoc{
		Version:  canvasesSchemaVersion,
		Canvases: records,
	})
}

func appendCanvasSnapshot(history []CanvasSnapshot, snap CanvasSnapshot) []CanvasSnapshot {
	out := make([]CanvasSnapshot, 0, len(history)+1)
	out = append(out, history...)
	out = append(out, snap)
	return trimCanvasHistory(out)
}

func trimCanvasHistory(history []CanvasSnapshot) []CanvasSnapshot {
	if len(history) == 0 {
		return nil
	}
	if len(history) > MaxCanvasHistory {
		history = history[len(history)-MaxCanvasHistory:]
	}
	return slices.Clone(history)
}

func sortCanvasRecords(records []CanvasRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if cmp := compareTimestampDesc(records[i].UpdatedAt, records[j].UpdatedAt); cmp != 0 {
			return cmp < 0
		}
		if records[i].Title != records[j].Title {
			return records[i].Title < records[j].Title
		}
		return records[i].ID < records[j].ID
	})
}

func cloneCanvasRecord(rec CanvasRecord) CanvasRecord {
	rec.History = slices.Clone(rec.History)
	if len(rec.State) == 0 {
		rec.State = nil
		return rec
	}
	if cloned, err := normalizeWidgetState(rec.State); err == nil {
		rec.State = cloned
	}
	return rec
}
