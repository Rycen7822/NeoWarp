package home

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/pathguard"
)

const (
	// WidgetsFileName is the atomic JSON store for a bot's persistent HomeWidgets.
	WidgetsFileName = "widgets.json"
	// MaxWidgetModelContextBytes is the hard UTF-8 byte cap for widget ModelContext summaries.
	MaxWidgetModelContextBytes = 8192

	widgetsSchemaVersion = 1
)

var (
	// ErrWidgetNotFound indicates no widget with the requested ID exists in widgets.json.
	ErrWidgetNotFound = errors.New("bots/home: widget not found")
	// ErrWidgetRevisionConflict indicates a stale revision targeted a field modified concurrently.
	ErrWidgetRevisionConflict = errors.New("bots/home: widget revision conflict")
	// ErrInvalidWidgetField indicates an empty or missing widget field key.
	ErrInvalidWidgetField = errors.New("bots/home: widget field key is required")
)

// HomeWidgetRecord represents a persistent interactive widget stored in <bot-home>/widgets.json.
type HomeWidgetRecord struct {
	ID           string         `json:"id"`
	Title        string         `json:"title"`
	Subtitle     string         `json:"subtitle,omitempty"`
	OpenUISource string         `json:"openui_source"`
	SurfaceID    string         `json:"surface_id,omitempty"`
	Revision     int64          `json:"revision"`
	State        map[string]any `json:"state,omitempty"`
	Pinned       bool           `json:"pinned"`
	UpdatedAt    string         `json:"updated_at"`
}

type storedWidgetRecord struct {
	HomeWidgetRecord
	FieldRevs map[string]int64 `json:"field_revs"`
}

type widgetsStoreDoc struct {
	Version int                  `json:"version"`
	Widgets []storedWidgetRecord `json:"widgets"`
}

// LoadWidgets reads all persistent widgets from <homeDir>/widgets.json in
// deterministic priority order (pinned first, then most recently updated).
func LoadWidgets(homeDir string) ([]HomeWidgetRecord, error) {
	if strings.TrimSpace(homeDir) == "" {
		return nil, errors.New("bots/home: home directory is required")
	}
	path := filepath.Join(homeDir, WidgetsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredWidgetsUnlocked(path)
	if err != nil {
		return nil, err
	}
	if len(records) == 0 {
		return nil, nil
	}
	sortStoredWidgets(records)
	out := make([]HomeWidgetRecord, len(records))
	for i := range records {
		out[i] = cloneWidgetRecord(records[i].HomeWidgetRecord)
	}
	return out, nil
}

// UpsertWidget atomically creates or updates a persistent widget in <homeDir>/widgets.json,
// monotonically advancing Revision and recording per-field revision metadata for conflict-safe edits.
func UpsertWidget(homeDir string, rec HomeWidgetRecord) (HomeWidgetRecord, error) {
	if strings.TrimSpace(homeDir) == "" {
		return HomeWidgetRecord{}, errors.New("bots/home: home directory is required")
	}
	path := filepath.Join(homeDir, WidgetsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredWidgetsUnlocked(path)
	if err != nil {
		return HomeWidgetRecord{}, err
	}

	normState, err := normalizeWidgetState(rec.State)
	if err != nil {
		return HomeWidgetRecord{}, fmt.Errorf("bots/home: normalize widget state: %w", err)
	}
	rec.ID = strings.TrimSpace(rec.ID)
	rec.SurfaceID = strings.TrimSpace(rec.SurfaceID)
	rec.State = normState
	if strings.TrimSpace(rec.UpdatedAt) == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	matchIdx := findWidgetIndex(records, rec.ID, rec.SurfaceID)
	if matchIdx >= 0 {
		existing := records[matchIdx]
		if rec.ID == "" {
			rec.ID = existing.ID
		}
		nextRev := existing.Revision + 1
		if nextRev < 1 {
			nextRev = 1
		}
		rec.Revision = nextRev
		fieldRevs := mergeUpsertFieldRevs(existing.State, existing.FieldRevs, existing.Revision, rec.State, nextRev)
		records[matchIdx] = storedWidgetRecord{
			HomeWidgetRecord: rec,
			FieldRevs:        fieldRevs,
		}
	} else {
		if rec.ID == "" {
			rec.ID = newShortID("widget")
		}
		if rec.Revision < 1 {
			rec.Revision = 1
		}
		fieldRevs := make(map[string]int64, len(rec.State))
		for k := range rec.State {
			fieldRevs[k] = rec.Revision
		}
		records = append(records, storedWidgetRecord{
			HomeWidgetRecord: rec,
			FieldRevs:        fieldRevs,
		})
	}

	sortStoredWidgets(records)
	if err := saveStoredWidgetsUnlocked(homeDir, path, records); err != nil {
		return HomeWidgetRecord{}, err
	}
	return cloneWidgetRecord(rec), nil
}

// DeleteWidget atomically removes the widget with id from <homeDir>/widgets.json.
func DeleteWidget(homeDir, id string) (bool, error) {
	if strings.TrimSpace(homeDir) == "" {
		return false, errors.New("bots/home: home directory is required")
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return false, nil
	}
	path := filepath.Join(homeDir, WidgetsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredWidgetsUnlocked(path)
	if err != nil {
		return false, err
	}
	idx := -1
	for i := range records {
		if records[i].ID == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}
	records = append(records[:idx], records[idx+1:]...)
	if err := saveStoredWidgetsUnlocked(homeDir, path, records); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyWidgetEdit updates a single state field on widgetID with optimistic concurrency control.
// When expectedRev trails the current revision, edits to fields untouched since expectedRev
// cleanly merge; edits to fields modified after expectedRev fail with ErrWidgetRevisionConflict.
func ApplyWidgetEdit(
	homeDir, widgetID, fieldKey string,
	value any,
	expectedRev int64,
) (HomeWidgetRecord, error) {
	if strings.TrimSpace(homeDir) == "" {
		return HomeWidgetRecord{}, errors.New("bots/home: home directory is required")
	}
	targetID := strings.TrimSpace(widgetID)
	key := strings.TrimSpace(fieldKey)
	if targetID == "" {
		return HomeWidgetRecord{}, ErrWidgetNotFound
	}
	if key == "" {
		return HomeWidgetRecord{}, ErrInvalidWidgetField
	}
	normVal, err := normalizeJSONValue(value)
	if err != nil {
		return HomeWidgetRecord{}, fmt.Errorf("bots/home: normalize widget field value: %w", err)
	}

	path := filepath.Join(homeDir, WidgetsFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	records, err := loadStoredWidgetsUnlocked(path)
	if err != nil {
		return HomeWidgetRecord{}, err
	}
	idx := -1
	for i := range records {
		if records[i].ID == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return HomeWidgetRecord{}, fmt.Errorf("%w: %s", ErrWidgetNotFound, targetID)
	}

	cur := records[idx]
	if expectedRev <= 0 || expectedRev > cur.Revision {
		return HomeWidgetRecord{}, fmt.Errorf(
			"%w: widget %q expected rev %d, current rev %d",
			ErrWidgetRevisionConflict, targetID, expectedRev, cur.Revision,
		)
	}
	if expectedRev < cur.Revision {
		if cur.FieldRevs == nil {
			return HomeWidgetRecord{}, fmt.Errorf(
				"%w: widget %q lacks field revision history (expected rev %d, current rev %d)",
				ErrWidgetRevisionConflict, targetID, expectedRev, cur.Revision,
			)
		}
		if fieldRev := cur.FieldRevs[key]; fieldRev > expectedRev {
			return HomeWidgetRecord{}, fmt.Errorf(
				"%w: widget %q field %q modified at rev %d (expected %d)",
				ErrWidgetRevisionConflict, targetID, key, fieldRev, expectedRev,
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

	sortStoredWidgets(records)
	if err := saveStoredWidgetsUnlocked(homeDir, path, records); err != nil {
		return HomeWidgetRecord{}, err
	}
	return cloneWidgetRecord(cur.HomeWidgetRecord), nil
}

func loadStoredWidgetsUnlocked(path string) ([]storedWidgetRecord, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, nil
	}
	if trimmed[0] == '[' {
		var list []storedWidgetRecord
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("bots/home: parse %s: %w", WidgetsFileName, err)
		}
		return list, nil
	}
	var doc widgetsStoreDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("bots/home: parse %s: %w", WidgetsFileName, err)
	}
	return doc.Widgets, nil
}

func saveStoredWidgetsUnlocked(homeDir, path string, records []storedWidgetRecord) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	if records == nil {
		records = []storedWidgetRecord{}
	}
	doc := widgetsStoreDoc{
		Version: widgetsSchemaVersion,
		Widgets: records,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(path, raw, 0o600)
}

func findWidgetIndex(records []storedWidgetRecord, id, surfaceID string) int {
	if id != "" {
		for i := range records {
			if records[i].ID == id {
				return i
			}
		}
		return -1
	}
	if surfaceID != "" {
		for i := range records {
			if records[i].SurfaceID == surfaceID {
				return i
			}
		}
	}
	return -1
}

func mergeUpsertFieldRevs(
	prevState map[string]any,
	prevRevs map[string]int64,
	prevRev int64,
	nextState map[string]any,
	nextRev int64,
) map[string]int64 {
	out := make(map[string]int64, len(prevRevs)+len(nextState))
	for k, r := range prevRevs {
		out[k] = r
	}
	for k := range prevState {
		if _, exists := out[k]; !exists {
			out[k] = prevRev
		}
	}
	for k, v := range nextState {
		oldVal, existed := prevState[k]
		if !existed || !jsonValuesEqual(oldVal, v) {
			out[k] = nextRev
		}
	}
	for k := range prevState {
		if _, stillPresent := nextState[k]; !stillPresent {
			out[k] = nextRev
		}
	}
	return out
}

func sortStoredWidgets(records []storedWidgetRecord) {
	sort.SliceStable(records, func(i, j int) bool {
		if records[i].Pinned != records[j].Pinned {
			return records[i].Pinned
		}
		if cmp := compareTimestampDesc(records[i].UpdatedAt, records[j].UpdatedAt); cmp != 0 {
			return cmp < 0
		}
		return records[i].ID < records[j].ID
	})
}

func compareTimestampDesc(a, b string) int {
	ta, errA := time.Parse(time.RFC3339Nano, strings.TrimSpace(a))
	tb, errB := time.Parse(time.RFC3339Nano, strings.TrimSpace(b))
	if errA == nil && errB == nil {
		if ta.After(tb) {
			return -1
		}
		if ta.Before(tb) {
			return 1
		}
		return 0
	}
	if a > b {
		return -1
	}
	if a < b {
		return 1
	}
	return 0
}

func normalizeWidgetState(state map[string]any) (map[string]any, error) {
	if len(state) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func normalizeJSONValue(v any) (any, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func jsonValuesEqual(a, b any) bool {
	rawA, errA := json.Marshal(a)
	rawB, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(rawA, rawB)
}

func cloneWidgetRecord(rec HomeWidgetRecord) HomeWidgetRecord {
	if len(rec.State) == 0 {
		rec.State = nil
		return rec
	}
	cloned, err := normalizeWidgetState(rec.State)
	if err == nil {
		rec.State = cloned
	}
	return rec
}
