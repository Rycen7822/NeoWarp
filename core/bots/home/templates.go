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

	"github.com/Rycen7822/NeoWarp/platform/pathguard"
)

const (
	// TemplatesFileName is the atomic JSON store for a bot's reusable OpenUI templates.
	TemplatesFileName = "templates.json"

	templatesSchemaVersion = 1
)

// SavedTemplate represents a reusable OpenUI template stored in <bot-home>/templates.json.
type SavedTemplate struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description,omitempty"`
	DataDescription string `json:"data_description,omitempty"`
	OpenUISource    string `json:"openui_source"`
	UpdatedAt       string `json:"updated_at"`
}

type templatesStoreDoc struct {
	Version   int             `json:"version"`
	Templates []SavedTemplate `json:"templates"`
}

// LoadTemplates reads all saved OpenUI templates from <homeDir>/templates.json
// sorted by UpdatedAt descending, then Name and ID ascending.
func LoadTemplates(homeDir string) ([]SavedTemplate, error) {
	if strings.TrimSpace(homeDir) == "" {
		return nil, errors.New("bots/home: home directory is required")
	}
	path := filepath.Join(homeDir, TemplatesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	items, err := loadTemplatesUnlocked(path)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return nil, nil
	}
	sortSavedTemplates(items)
	return items, nil
}

// SaveTemplate atomically creates or updates a reusable OpenUI template in <homeDir>/templates.json.
func SaveTemplate(homeDir string, tpl SavedTemplate) (SavedTemplate, error) {
	if strings.TrimSpace(homeDir) == "" {
		return SavedTemplate{}, errors.New("bots/home: home directory is required")
	}
	path := filepath.Join(homeDir, TemplatesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	items, err := loadTemplatesUnlocked(path)
	if err != nil {
		return SavedTemplate{}, err
	}

	tpl.ID = strings.TrimSpace(tpl.ID)
	if tpl.ID == "" {
		tpl.ID = newShortID("tpl")
	}
	if strings.TrimSpace(tpl.UpdatedAt) == "" {
		tpl.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	replaced := false
	for i := range items {
		if items[i].ID == tpl.ID {
			items[i] = tpl
			replaced = true
			break
		}
	}
	if !replaced {
		items = append(items, tpl)
	}
	sortSavedTemplates(items)
	if err := saveTemplatesUnlocked(homeDir, path, items); err != nil {
		return SavedTemplate{}, err
	}
	return tpl, nil
}

// DeleteTemplate atomically removes the template with id from <homeDir>/templates.json.
func DeleteTemplate(homeDir, id string) (bool, error) {
	if strings.TrimSpace(homeDir) == "" {
		return false, errors.New("bots/home: home directory is required")
	}
	targetID := strings.TrimSpace(id)
	if targetID == "" {
		return false, nil
	}
	path := filepath.Join(homeDir, TemplatesFileName)
	unlock := pathguard.LockPath(path)
	defer unlock()

	items, err := loadTemplatesUnlocked(path)
	if err != nil {
		return false, err
	}
	idx := -1
	for i := range items {
		if items[i].ID == targetID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}
	items = append(items[:idx], items[idx+1:]...)
	if err := saveTemplatesUnlocked(homeDir, path, items); err != nil {
		return false, err
	}
	return true, nil
}

func loadTemplatesUnlocked(path string) ([]SavedTemplate, error) {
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
		var list []SavedTemplate
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, fmt.Errorf("bots/home: parse %s: %w", TemplatesFileName, err)
		}
		return list, nil
	}
	var doc templatesStoreDoc
	if err := json.Unmarshal(trimmed, &doc); err != nil {
		return nil, fmt.Errorf("bots/home: parse %s: %w", TemplatesFileName, err)
	}
	return doc.Templates, nil
}

func saveTemplatesUnlocked(homeDir, path string, items []SavedTemplate) error {
	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		return err
	}
	if items == nil {
		items = []SavedTemplate{}
	}
	doc := templatesStoreDoc{
		Version:   templatesSchemaVersion,
		Templates: items,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	return pathguard.WriteFileAtomic(path, raw, 0o600)
}

func sortSavedTemplates(items []SavedTemplate) {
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
