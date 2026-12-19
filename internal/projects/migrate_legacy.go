package projects

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/internal/domain"
	"github.com/Rycen7822/NeoWarp/internal/workspace/sessions"
)

func (s *Service) migrateLegacyIfEmpty(ctx context.Context) error {
	s.migrateMu.Lock()
	defer s.migrateMu.Unlock()
	if s.legacyChecked {
		return nil
	}

	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects`).Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		s.legacyChecked = true
		return nil
	}

	cat, found, err := s.loadLegacyCatalogReadOnly()
	if err != nil || !found || len(cat.Projects) == 0 {
		s.legacyChecked = true
		return nil
	}

	ordered := append([]domain.Project(nil), cat.Projects...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if !ordered[i].LastUsed.Equal(ordered[j].LastUsed) {
			return ordered[i].LastUsed.Before(ordered[j].LastUsed)
		}
		return ordered[i].ID < ordered[j].ID
	})

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	var recheck int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM projects`).Scan(&recheck); err != nil {
		return err
	}
	if recheck > 0 {
		s.legacyChecked = true
		return nil
	}

	nowStr := s.nowISO()
	var existingProjects []Project
	seenEnvPath := make(map[string]struct{})

	for idx, lp := range ordered {
		dir := strings.TrimSpace(lp.Directory)
		if dir == "" {
			continue
		}
		envID := EnvLocalID
		envKind := EnvKindLocal
		wslDistro := ""
		label := localEnvLabel()
		if !lp.Host.IsLocal() {
			wslDistro = strings.TrimSpace(lp.Host.Distro)
			if wslDistro == "" {
				continue
			}
			envID = WSLEnvID(wslDistro)
			envKind = EnvKindWSL
			label = wslDistro
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO runtime_environments
			 (id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at)
			 VALUES (?, ?, ?, ?, '', 0, ?, ?)`,
			envID, envKind, label, wslDistro, nowStr, nowStr,
		); err != nil {
			return err
		}

		dedupKey := envID + "\x00" + strings.ToLower(dir)
		if _, dup := seenEnvPath[dedupKey]; dup {
			continue
		}
		seenEnvPath[dedupKey] = struct{}{}

		projID := strings.TrimSpace(lp.ID)
		if projID == "" {
			projID = newID("proj")
		}
		displayName := pathBaseName(dir)
		if displayName == "" {
			displayName = dir
		}
		projKind := ProjectKindFolder
		if envKind == EnvKindLocal {
			if _, statErr := os.Stat(filepath.Join(dir, ".git")); statErr == nil {
				projKind = ProjectKindGit
			}
		}
		iconKind, iconValue, badgeColor := AssignDefaultAppearance(displayName, existingProjects)
		ts := nowStr
		if !lp.LastUsed.IsZero() {
			ts = formatTimestamp(lp.LastUsed)
		}

		if _, err := tx.ExecContext(
			ctx,
			`INSERT OR IGNORE INTO projects
			 (id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projID, displayName, projKind, iconKind, iconValue, badgeColor, idx, ts, ts,
		); err != nil {
			return err
		}

		setupID := newID("hs")
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO project_host_setups
			 (id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at)
			 VALUES (?, ?, ?, ?, '', '', ?, ?)`,
			setupID, projID, envID, dir, ts, ts,
		); err != nil {
			return err
		}

		wsID := newID("ws")
		pinned := 0
		if lp.Pinned {
			pinned = 1
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO workspaces
			 (id, project_id, host_setup_id, env_id, path, branch, is_main, display_name, pinned, unread, note, last_activity_at, created_at)
			 VALUES (?, ?, ?, ?, ?, '', 1, '', ?, 0, '', ?, ?)`,
			wsID, projID, setupID, envID, dir, pinned, ts, ts,
		); err != nil {
			return err
		}

		existingProjects = append(existingProjects, Project{
			ID:          projID,
			DisplayName: displayName,
			Kind:        projKind,
			IconKind:    iconKind,
			IconValue:   iconValue,
			BadgeColor:  badgeColor,
			ManualOrder: idx,
			CreatedAt:   ts,
			UpdatedAt:   ts,
		})
	}

	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	s.legacyChecked = true
	return nil
}

func (s *Service) loadLegacyCatalogReadOnly() (domain.Catalog, bool, error) {
	candidates := make([]string, 0, 3)
	if strings.TrimSpace(s.legacySessionsPath) != "" {
		candidates = append(candidates, s.legacySessionsPath)
	}
	if strings.TrimSpace(s.dataDir) != "" {
		candidates = append(candidates,
			filepath.Join(s.dataDir, sessions.CatalogFileName),
			filepath.Join(s.dataDir, "sessions.json"),
		)
	}
	for _, p := range candidates {
		raw, err := os.ReadFile(p)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return domain.Catalog{}, false, err
		}
		if len(raw) == 0 {
			continue
		}
		var catFile sessions.CatalogFile
		if err := json.Unmarshal(raw, &catFile); err == nil && len(catFile.Catalog.Projects) > 0 {
			return catFile.Catalog, true, nil
		}
		if cat, _, _, err := sessions.Parse020Catalog(raw); err == nil && len(cat.Projects) > 0 {
			return cat, true, nil
		}
	}
	if strings.TrimSpace(s.dataDir) != "" {
		loaded, err := sessions.NewStore(s.dataDir).Load()
		if err == nil && len(loaded.Catalog.Projects) > 0 {
			return loaded.Catalog, true, nil
		}
	}
	return domain.Catalog{}, false, nil
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}
