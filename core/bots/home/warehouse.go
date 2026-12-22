package home

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/openuilang"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// WarehouseFileName is the atomic JSON store for global reusable OpenUI templates.
	WarehouseFileName = "warehouse.json"

	warehouseSchemaVersion = 1
	maxSurfaceIDLen        = 128
)

var (
	// ErrWarehouseTemplateNotFound indicates no template matches the requested ID.
	ErrWarehouseTemplateNotFound = errors.New("bots/home: warehouse template not found")
	// ErrInvalidWarehouseTemplate indicates a template failed slug, name, or root validation.
	ErrInvalidWarehouseTemplate = errors.New("bots/home: invalid warehouse template")
)

// WarehouseTemplate represents a full reusable OpenUI template across builtin, global, or bot scopes.
type WarehouseTemplate struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	Tags            []string `json:"tags,omitempty"`
	DataDescription string   `json:"data_description,omitempty"`
	OpenUISource    string   `json:"openui_source"`
	Scope           string   `json:"scope,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
}

// WarehouseSummary exposes progressive-disclosure metadata for a WarehouseTemplate without OpenUISource.
type WarehouseSummary struct {
	ID              string   `json:"id"`
	Name            string   `json:"name"`
	Description     string   `json:"description"`
	Tags            []string `json:"tags,omitempty"`
	DataDescription string   `json:"data_description,omitempty"`
	Scope           string   `json:"scope,omitempty"`
	UpdatedAt       string   `json:"updated_at,omitempty"`
}

type warehouseStoreDoc struct {
	Version   int                 `json:"version"`
	Templates []WarehouseTemplate `json:"templates"`
}

// ListWarehouse merges builtin < global < bot templates by ID, filters by query and exact tag,
// and returns deterministic metadata-only summaries without OpenUISource.
func ListWarehouse(dataDir, botHomeDir, query, tag string) ([]WarehouseSummary, error) {
	merged := make(map[string]WarehouseTemplate)
	for _, tpl := range BuiltinWarehouseTemplates() {
		tpl.Scope = "builtin"
		merged[tpl.ID] = tpl
	}

	if strings.TrimSpace(dataDir) != "" {
		globalItems, err := loadGlobalWarehouse(dataDir)
		if err != nil {
			return nil, err
		}
		for _, tpl := range globalItems {
			tpl.Scope = "global"
			merged[tpl.ID] = cloneWarehouseTemplate(tpl)
		}
	}

	if strings.TrimSpace(botHomeDir) != "" {
		botItems, err := LoadTemplates(botHomeDir)
		if err != nil {
			return nil, err
		}
		for _, bt := range botItems {
			merged[bt.ID] = savedTemplateToWarehouse(bt)
		}
	}

	q := strings.ToLower(strings.TrimSpace(query))
	tagFilter := strings.TrimSpace(tag)
	items := make([]WarehouseTemplate, 0, len(merged))
	for _, tpl := range merged {
		if !matchesWarehouseFilter(tpl, q, tagFilter) {
			continue
		}
		items = append(items, tpl)
	}
	sortWarehouseTemplates(items)

	out := make([]WarehouseSummary, len(items))
	for i, tpl := range items {
		out[i] = WarehouseSummary{
			ID:              tpl.ID,
			Name:            tpl.Name,
			Description:     tpl.Description,
			Tags:            slices.Clone(tpl.Tags),
			DataDescription: tpl.DataDescription,
			Scope:           tpl.Scope,
			UpdatedAt:       tpl.UpdatedAt,
		}
	}
	return out, nil
}

// GetWarehouseTemplate resolves a template by ID in bot -> global -> builtin precedence
// and returns the template along with its parsed top-level statement names.
func GetWarehouseTemplate(dataDir, botHomeDir, id string) (WarehouseTemplate, []string, error) {
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return WarehouseTemplate{}, nil, ErrWarehouseTemplateNotFound
	}

	if strings.TrimSpace(botHomeDir) != "" {
		botItems, err := LoadTemplates(botHomeDir)
		if err != nil {
			return WarehouseTemplate{}, nil, err
		}
		for _, bt := range botItems {
			if bt.ID == targetID {
				tpl := savedTemplateToWarehouse(bt)
				return tpl, openuilang.StatementNames(tpl.OpenUISource), nil
			}
		}
	}

	if strings.TrimSpace(dataDir) != "" {
		globalItems, err := loadGlobalWarehouse(dataDir)
		if err != nil {
			return WarehouseTemplate{}, nil, err
		}
		for _, gt := range globalItems {
			if gt.ID == targetID {
				gt.Scope = "global"
				cloned := cloneWarehouseTemplate(gt)
				return cloned, openuilang.StatementNames(cloned.OpenUISource), nil
			}
		}
	}

	for _, bi := range BuiltinWarehouseTemplates() {
		if bi.ID == targetID {
			return bi, openuilang.StatementNames(bi.OpenUISource), nil
		}
	}

	return WarehouseTemplate{}, nil, fmt.Errorf("%w: %s", ErrWarehouseTemplateNotFound, targetID)
}

// SaveWarehouseTemplate validates slug, name, and OpenUI root, then atomically upserts
// the template into <dataDir>/warehouse.json with Scope "global".
func SaveWarehouseTemplate(dataDir string, tpl WarehouseTemplate) (WarehouseTemplate, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return WarehouseTemplate{}, err
	}

	tpl.Name = strings.TrimSpace(tpl.Name)
	if tpl.Name == "" {
		return WarehouseTemplate{}, fmt.Errorf("%w: name is required", ErrInvalidWarehouseTemplate)
	}
	tpl.ID = strings.TrimSpace(tpl.ID)
	if tpl.ID == "" {
		tpl.ID = DeriveSlug(tpl.Name, "tpl")
		if len(tpl.ID) > maxSurfaceIDLen {
			tpl.ID = strings.TrimRight(tpl.ID[:maxSurfaceIDLen], "-")
			if ValidateSlug(tpl.ID) != nil {
				tpl.ID = newShortID("tpl")
			}
		}
	} else if len(tpl.ID) > maxSurfaceIDLen || ValidateSlug(tpl.ID) != nil {
		return WarehouseTemplate{}, fmt.Errorf("%w: invalid template id %q", ErrInvalidWarehouseTemplate, tpl.ID)
	}
	if !openuilang.HasRoot(tpl.OpenUISource) {
		return WarehouseTemplate{}, fmt.Errorf("%w: openui_source must define a valid root", ErrInvalidWarehouseTemplate)
	}

	tpl.Description = strings.TrimSpace(tpl.Description)
	tpl.DataDescription = strings.TrimSpace(tpl.DataDescription)
	tpl.Tags = normalizeWarehouseTags(tpl.Tags)
	tpl.Scope = "global"
	if strings.TrimSpace(tpl.UpdatedAt) == "" {
		tpl.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	path := filepath.Join(dataDir, WarehouseFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	items, err := loadWarehouseUnlocked(path)
	if err != nil {
		return WarehouseTemplate{}, err
	}
	if idx := slices.IndexFunc(items, func(it WarehouseTemplate) bool { return it.ID == tpl.ID }); idx >= 0 {
		items[idx] = cloneWarehouseTemplate(tpl)
	} else {
		items = append(items, cloneWarehouseTemplate(tpl))
	}
	sortWarehouseTemplates(items)
	if err := saveWarehouseUnlocked(dataDir, path, items); err != nil {
		return WarehouseTemplate{}, err
	}
	return cloneWarehouseTemplate(tpl), nil
}

// DeleteWarehouseTemplate atomically removes a custom global template by ID from <dataDir>/warehouse.json.
func DeleteWarehouseTemplate(dataDir, id string) (bool, error) {
	if err := requireDir(dataDir, "data directory"); err != nil {
		return false, err
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return false, nil
	}
	path := filepath.Join(dataDir, WarehouseFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	items, err := loadWarehouseUnlocked(path)
	if err != nil {
		return false, err
	}
	idx := slices.IndexFunc(items, func(it WarehouseTemplate) bool { return it.ID == targetID })
	if idx < 0 {
		return false, nil
	}
	items = append(items[:idx], items[idx+1:]...)
	if err := saveWarehouseUnlocked(dataDir, path, items); err != nil {
		return false, err
	}
	return true, nil
}

func loadGlobalWarehouse(dataDir string) ([]WarehouseTemplate, error) {
	path := filepath.Join(dataDir, WarehouseFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()
	return loadWarehouseUnlocked(path)
}

func loadWarehouseUnlocked(path string) ([]WarehouseTemplate, error) {
	return readJSONStore(path, WarehouseFileName, func(doc warehouseStoreDoc) []WarehouseTemplate {
		return doc.Templates
	})
}

func saveWarehouseUnlocked(dataDir, path string, items []WarehouseTemplate) error {
	if items == nil {
		items = []WarehouseTemplate{}
	}
	return writeJSONStore(dataDir, path, warehouseStoreDoc{
		Version:   warehouseSchemaVersion,
		Templates: items,
	})
}

func requireDir(dir, label string) error {
	if strings.TrimSpace(dir) == "" {
		return fmt.Errorf("bots/home: %s is required", label)
	}
	return nil
}

func validateSurfaceID(id string) error {
	if len(id) > maxSurfaceIDLen {
		return fmt.Errorf("%w: %q", ErrInvalidSlug, id)
	}
	return ValidateSlug(id)
}

func readJSONStore[T any, Doc any](path, fileName string, extract func(Doc) []T) ([]T, error) {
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
		var list []T
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("bots/home: parse %s: %w", fileName, err)
		}
		return list, nil
	}
	var doc Doc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("bots/home: parse %s: %w", fileName, err)
	}
	return extract(doc), nil
}

func writeJSONStore(dir, path string, doc any) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(path, raw, 0o600)
}

func savedTemplateToWarehouse(bt SavedTemplate) WarehouseTemplate {
	return WarehouseTemplate{
		ID:              bt.ID,
		Name:            bt.Name,
		Description:     bt.Description,
		DataDescription: bt.DataDescription,
		OpenUISource:    bt.OpenUISource,
		Scope:           "bot",
		UpdatedAt:       bt.UpdatedAt,
	}
}

func normalizeWarehouseTags(tags []string) []string {
	if len(tags) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(tags))
	out := make([]string, 0, len(tags))
	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		if t == "" {
			continue
		}
		if _, dup := seen[t]; dup {
			continue
		}
		seen[t] = struct{}{}
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func matchesWarehouseFilter(tpl WarehouseTemplate, queryLower, tagFilter string) bool {
	if tagFilter != "" && !slices.Contains(tpl.Tags, tagFilter) {
		return false
	}
	if queryLower == "" {
		return true
	}
	if strings.Contains(strings.ToLower(tpl.ID), queryLower) ||
		strings.Contains(strings.ToLower(tpl.Name), queryLower) ||
		strings.Contains(strings.ToLower(tpl.Description), queryLower) {
		return true
	}
	for _, t := range tpl.Tags {
		if strings.Contains(strings.ToLower(t), queryLower) {
			return true
		}
	}
	return false
}

func sortWarehouseTemplates(items []WarehouseTemplate) {
	sort.SliceStable(items, func(i, j int) bool {
		if cmp := compareTimestampDesc(items[i].UpdatedAt, items[j].UpdatedAt); cmp != 0 {
			return cmp < 0
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].ID < items[j].ID
	})
}

func cloneWarehouseTemplate(tpl WarehouseTemplate) WarehouseTemplate {
	tpl.Tags = slices.Clone(tpl.Tags)
	return tpl
}
