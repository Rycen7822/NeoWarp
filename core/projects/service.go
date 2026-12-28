package projects

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type Options struct {
	DB            *sql.DB
	ReaderDB      *sql.DB
	DataDir       string
	WSLProbe      WSLDistroLister
	SSHConfigPath string
	LocalGit      *wsgit.Service
	SSHBinary     string
	Now           func() time.Time
}

const wslDiscoveryCacheTTL = 12 * time.Second

type Service struct {
	db              *sql.DB
	readerDB        *sql.DB
	dataDir         string
	wslProbe        WSLDistroLister
	sshConfigPath   string
	localGit        *wsgit.Service
	sshBin          string
	nowFn           func() time.Time
	localEnvEnsured atomic.Bool

	wslCacheMu    sync.Mutex
	wslCacheAt    time.Time
	wslCacheValid bool
	wslCacheEnvs  []Environment
	wslSyncedSig  string
}

// New constructs a Service and ensures the local runtime environment row exists.
func New(ctx context.Context, opts Options) (*Service, error) {
	if opts.DB == nil {
		return nil, fmt.Errorf("%w: nil database", ErrInvalidArgument)
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	localGit := opts.LocalGit
	if localGit == nil {
		localGit = wsgit.NewLocalService()
	}
	wslProbe := opts.WSLProbe
	if wslProbe == nil && runtime.GOOS == "windows" {
		wslProbe = NewWSLProbe("", nil)
	}
	sshBin := strings.TrimSpace(opts.SSHBinary)
	if sshBin == "" {
		sshBin = defaultSSHBinary
	}

	readerDB := opts.ReaderDB
	if readerDB == nil {
		readerDB = opts.DB
	}
	s := &Service{
		db:            opts.DB,
		readerDB:      readerDB,
		dataDir:       strings.TrimSpace(opts.DataDir),
		wslProbe:      wslProbe,
		sshConfigPath: strings.TrimSpace(opts.SSHConfigPath),
		localGit:      localGit,
		sshBin:        sshBin,
		nowFn:         nowFn,
	}
	if err := s.ensureLocalEnvironment(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (s *Service) readDB() *sql.DB {
	if s.readerDB != nil {
		return s.readerDB
	}
	return s.db
}

// ListEnvironments returns local, dynamically discovered WSL 2 distros, saved
// SSH hosts, and importable ~/.ssh/config candidates.
func (s *Service) ListEnvironments(ctx context.Context) (rpcv1.EnvListResult, error) {
	envs, err := s.loadAndSyncEnvironments(ctx)
	if err != nil {
		return rpcv1.EnvListResult{}, err
	}
	candidates, err := ParseSSHConfigFile(s.sshConfigPath)
	if err != nil {
		candidates = nil
	}
	savedSSHs := make(map[string]struct{})
	for _, env := range envs {
		if env.Kind != EnvKindSSH {
			continue
		}
		savedSSHs[strings.ToLower(env.ID)] = struct{}{}
		savedSSHs[strings.ToLower(env.Label)] = struct{}{}
		if env.SSHConfig != nil {
			savedSSHs[strings.ToLower(env.SSHConfig.Host)] = struct{}{}
		}
	}
	for i := range candidates {
		aliasLow := strings.ToLower(candidates[i].Alias)
		slugID := "ssh:" + slugify(candidates[i].Alias)
		_, byAlias := savedSSHs[aliasLow]
		_, byID := savedSSHs[slugID]
		candidates[i].AlreadyAdded = byAlias || byID
	}
	return rpcv1.EnvListResult{
		Environments:        envs,
		SSHConfigCandidates: candidates,
	}, nil
}

func (s *Service) UpsertSSHEnvironment(ctx context.Context, req rpcv1.EnvSSHUpsertParams) (Environment, error) {
	if err := ValidateSSHConfig(req.SSHConfig); err != nil {
		return Environment{}, err
	}
	label := strings.TrimSpace(req.Label)
	if label == "" {
		label = req.SSHConfig.Host
	}
	envID := strings.TrimSpace(req.ID)
	if envID == "" {
		envID = "ssh:" + slugify(label)
	} else {
		if !strings.HasPrefix(envID, "ssh:") {
			envID = "ssh:" + slugify(envID)
		}
		if envID == "ssh:" {
			return Environment{}, fmt.Errorf("%w: invalid ssh environment id", ErrInvalidArgument)
		}
	}

	rawCfg, err := json.Marshal(req.SSHConfig)
	if err != nil {
		return Environment{}, err
	}
	now := s.nowISO()
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO runtime_environments
		 (id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at)
		 VALUES (?, 'ssh', ?, '', ?, 0, ?, ?)
		 ON CONFLICT(id) DO UPDATE SET
		   label = excluded.label,
		   ssh_config_json = excluded.ssh_config_json,
		   auto_discovered = 0,
		   updated_at = excluded.updated_at
		 WHERE runtime_environments.kind = 'ssh'`,
		envID, label, string(rawCfg), now, now,
	); err != nil {
		return Environment{}, err
	}
	return s.getEnvironment(ctx, envID)
}

func (s *Service) DeleteSSHEnvironment(ctx context.Context, req rpcv1.EnvSSHDeleteParams) (rpcv1.EnvSSHDeleteResult, error) {
	envID := strings.TrimSpace(req.EnvID)
	if envID == "" || envID == EnvLocalID || !strings.HasPrefix(envID, "ssh:") {
		return rpcv1.EnvSSHDeleteResult{}, fmt.Errorf("%w: valid ssh env_id is required", ErrInvalidArgument)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM runtime_environments WHERE id = ? AND kind = 'ssh'`, envID)
	if err != nil {
		return rpcv1.EnvSSHDeleteResult{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return rpcv1.EnvSSHDeleteResult{}, err
	}
	if affected == 0 {
		return rpcv1.EnvSSHDeleteResult{}, fmt.Errorf("%w: ssh environment %q", ErrNotFound, envID)
	}
	return rpcv1.EnvSSHDeleteResult{OK: true, EnvID: envID}, nil
}

// ImportSSHConfig imports selected (or all safe) concrete hosts from ~/.ssh/config.
func (s *Service) ImportSSHConfig(
	ctx context.Context,
	req rpcv1.EnvSSHImportConfigParams,
) (rpcv1.EnvSSHImportConfigResult, error) {
	cfgPath := strings.TrimSpace(req.ConfigPath)
	if cfgPath == "" {
		cfgPath = s.sshConfigPath
	}
	candidates, err := ParseSSHConfigFile(cfgPath)
	if err != nil {
		return rpcv1.EnvSSHImportConfigResult{}, err
	}
	filter := make(map[string]struct{}, len(req.Aliases))
	for _, a := range req.Aliases {
		if trimmed := strings.ToLower(strings.TrimSpace(a)); trimmed != "" {
			filter[trimmed] = struct{}{}
		}
	}
	imported := make([]Environment, 0, len(candidates))
	for _, cand := range candidates {
		if len(filter) > 0 {
			if _, ok := filter[strings.ToLower(cand.Alias)]; !ok {
				continue
			}
		}
		cfg := cand.Config
		if cfgPath != "" && cfg.ConfigFile == "" {
			cfg.ConfigFile = cfgPath
		}
		env, err := s.UpsertSSHEnvironment(ctx, rpcv1.EnvSSHUpsertParams{
			ID:        "ssh:" + slugify(cand.Alias),
			Label:     cand.Alias,
			SSHConfig: cfg,
		})
		if err != nil {
			return rpcv1.EnvSSHImportConfigResult{}, err
		}
		imported = append(imported, env)
	}
	return rpcv1.EnvSSHImportConfigResult{Imported: imported}, nil
}

func (s *Service) BrowseDir(ctx context.Context, req rpcv1.EnvBrowseDirParams) (rpcv1.EnvBrowseDirResult, error) {
	env, err := s.resolveEnvironment(ctx, req.EnvID)
	if err != nil {
		return rpcv1.EnvBrowseDirResult{}, err
	}
	return s.browseDirForEnv(ctx, env, req.Path)
}

func (s *Service) Catalog(ctx context.Context, req rpcv1.ProjectCatalogParams) (CatalogSnapshot, error) {
	envs, err := s.loadAndSyncEnvironments(ctx)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	projs, err := s.listProjects(ctx, req.IncludeHidden)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	visibleProjIDs := make(map[string]struct{}, len(projs))
	for _, p := range projs {
		visibleProjIDs[p.ID] = struct{}{}
	}
	setups, err := s.listHostSetups(ctx, visibleProjIDs)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	workspaces, err := s.listWorkspaces(ctx, visibleProjIDs, req.IncludeArchived)
	if err != nil {
		return CatalogSnapshot{}, err
	}
	if err := s.attachChatSessions(ctx, workspaces); err != nil {
		return CatalogSnapshot{}, err
	}
	return CatalogSnapshot{
		Environments: envs,
		Projects:     projs,
		HostSetups:   setups,
		Workspaces:   workspaces,
	}, nil
}

func (s *Service) InspectProject(
	ctx context.Context,
	req rpcv1.ProjectInspectParams,
) (rpcv1.ProjectInspectResult, error) {
	env, err := s.resolveEnvironment(ctx, req.EnvID)
	if err != nil {
		return rpcv1.ProjectInspectResult{}, err
	}
	normPath, err := normalizeEnvPath(env, req.Path)
	if err != nil {
		return rpcv1.ProjectInspectResult{}, err
	}
	exists, err := s.dirExistsForEnv(ctx, env, normPath)
	if err != nil {
		return rpcv1.ProjectInspectResult{}, err
	}
	if !exists {
		return rpcv1.ProjectInspectResult{}, fmt.Errorf("%w: directory %q does not exist", ErrNotFound, normPath)
	}

	gitSvc, err := s.gitServiceForEnv(env)
	if err != nil {
		return rpcv1.ProjectInspectResult{}, err
	}
	insp, err := gitSvc.InspectRepo(ctx, normPath)
	if err != nil {
		return rpcv1.ProjectInspectResult{}, err
	}

	out := rpcv1.ProjectInspectResult{
		EnvID:         env.ID,
		ResolvedPath:  normPath,
		IsGit:         insp.IsGit,
		RepoRoot:      insp.Root,
		Branch:        insp.Branch,
		SuggestedName: pathBaseName(normPath),
	}
	checkPath := normPath
	if insp.IsGit && insp.Root != "" {
		checkPath = insp.Root
		out.SuggestedName = pathBaseName(insp.Root)
		if wts, wtErr := gitSvc.ListWorktrees(ctx, insp.Root); wtErr == nil {
			for _, wt := range wts {
				if wt.Bare {
					continue
				}
				out.Worktrees = append(out.Worktrees, WorktreePreview{
					Path:     wt.Path,
					Branch:   wt.Branch,
					IsMain:   wt.IsMain,
					Detached: wt.Detached,
				})
			}
		}
	}
	if existingID, found := s.findExistingProjectByEnvPath(ctx, env, checkPath); found {
		out.AlreadyAdded = true
		out.ExistingProjectID = existingID
	}
	return out, nil
}

func (s *Service) AddProject(ctx context.Context, req rpcv1.ProjectAddParams) (rpcv1.ProjectAddResult, error) {
	env, err := s.resolveEnvironment(ctx, req.EnvID)
	if err != nil {
		return rpcv1.ProjectAddResult{}, err
	}
	gitSvc, err := s.gitServiceForEnv(env)
	if err != nil {
		return rpcv1.ProjectAddResult{}, err
	}

	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		mode = AddModeExisting
	}
	reqKind := strings.ToLower(strings.TrimSpace(req.Kind))
	if reqKind != "" && reqKind != ProjectKindGit && reqKind != ProjectKindFolder {
		return rpcv1.ProjectAddResult{}, fmt.Errorf("%w: invalid project kind %q", ErrInvalidArgument, req.Kind)
	}

	var targetPath string
	var projKind string
	var mainBranch string
	var discoveredWTs []wsgit.WorktreeInfo

	switch mode {
	case AddModeExisting:
		normPath, err := normalizeEnvPath(env, req.Path)
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		exists, err := s.dirExistsForEnv(ctx, env, normPath)
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		if !exists {
			return rpcv1.ProjectAddResult{}, fmt.Errorf("%w: directory %q does not exist", ErrNotFound, normPath)
		}
		if reqKind == ProjectKindFolder {
			targetPath = normPath
			projKind = ProjectKindFolder
		} else {
			insp, err := gitSvc.InspectRepo(ctx, normPath)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			if insp.IsGit {
				targetPath = insp.Root
				projKind = ProjectKindGit
				mainBranch = insp.Branch
			} else if reqKind == ProjectKindGit {
				if err := gitSvc.Init(ctx, normPath, req.DefaultBranch); err != nil {
					return rpcv1.ProjectAddResult{}, err
				}
				targetPath = normPath
				projKind = ProjectKindGit
				if insp2, err := gitSvc.InspectRepo(ctx, normPath); err == nil {
					mainBranch = insp2.Branch
				}
			} else {
				targetPath = normPath
				projKind = ProjectKindFolder
			}
		}

	case AddModeClone:
		repoURL := strings.TrimSpace(req.RepoURL)
		if repoURL == "" {
			return rpcv1.ProjectAddResult{}, fmt.Errorf("%w: repo_url is required for clone", ErrInvalidArgument)
		}
		parentDir := strings.TrimSpace(req.ParentDir)
		var normParent string
		if strings.TrimSpace(req.Path) != "" {
			targetPath, err = normalizeEnvPath(env, req.Path)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			normParent = envParentDir(env, targetPath)
		} else {
			normParent, err = normalizeEnvPath(env, parentDir)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			dirName := strings.TrimSpace(req.Name)
			if dirName == "" {
				dirName = deriveCloneDirName(repoURL)
			}
			targetPath, err = joinEnvChildDir(env, normParent, dirName)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
		}
		if err := s.mkdirForEnv(ctx, env, normParent); err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		clonedPath, err := gitSvc.Clone(ctx, normParent, repoURL, targetPath)
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		targetPath = clonedPath
		projKind = ProjectKindGit
		if insp, err := gitSvc.InspectRepo(ctx, targetPath); err == nil && insp.IsGit {
			if insp.Root != "" {
				targetPath = insp.Root
			}
			mainBranch = insp.Branch
		}

	case AddModeCreate:
		var normParent string
		if strings.TrimSpace(req.Path) != "" {
			targetPath, err = normalizeEnvPath(env, req.Path)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			normParent = envParentDir(env, targetPath)
		} else {
			normParent, err = normalizeEnvPath(env, req.ParentDir)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			targetPath, err = joinEnvChildDir(env, normParent, req.Name)
			if err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
		}
		exists, err := s.dirExistsForEnv(ctx, env, targetPath)
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		if exists {
			return rpcv1.ProjectAddResult{}, fmt.Errorf(
				"%w: directory %q already exists; open it as an existing folder instead", ErrConflict, targetPath,
			)
		}
		if normParent != "" {
			parentExists, pErr := s.dirExistsForEnv(ctx, env, normParent)
			if pErr != nil {
				return rpcv1.ProjectAddResult{}, pErr
			}
			if parentExists {
				if parentInsp, inspErr := gitSvc.InspectRepo(ctx, normParent); inspErr == nil && parentInsp.IsGit {
					repoRoot := firstNonEmpty(parentInsp.Root, normParent)
					return rpcv1.ProjectAddResult{}, fmt.Errorf(
						"%w: parent directory %q is already inside Git repository %q; open the existing folder instead",
						ErrConflict, normParent, repoRoot,
					)
				}
			}
		}
		if err := s.mkdirForEnv(ctx, env, targetPath); err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		if reqKind == ProjectKindGit {
			if err := gitSvc.Init(ctx, targetPath, req.DefaultBranch); err != nil {
				return rpcv1.ProjectAddResult{}, err
			}
			projKind = ProjectKindGit
			if insp, err := gitSvc.InspectRepo(ctx, targetPath); err == nil {
				mainBranch = insp.Branch
			}
		} else {
			projKind = ProjectKindFolder
		}

	default:
		return rpcv1.ProjectAddResult{}, fmt.Errorf("%w: unsupported add mode %q", ErrInvalidArgument, req.Mode)
	}

	if existingID, dup := s.findExistingProjectByEnvPath(ctx, env, targetPath); dup {
		return rpcv1.ProjectAddResult{}, fmt.Errorf(
			"%w: directory %q is already registered under project %s", ErrConflict, targetPath, existingID,
		)
	}

	defaultBaseRef := mainBranch
	if projKind == ProjectKindGit {
		if br, brErr := gitSvc.ListBranches(ctx, targetPath); brErr == nil && br.DefaultBranch != "" {
			defaultBaseRef = br.DefaultBranch
		}
		if wts, wtErr := gitSvc.ListWorktrees(ctx, targetPath); wtErr == nil {
			discoveredWTs = wts
		}
	}

	now := s.nowISO()
	var proj Project
	creatingProject := strings.TrimSpace(req.ProjectID) == ""

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return rpcv1.ProjectAddResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()

	if creatingProject {
		displayName := strings.TrimSpace(req.Name)
		if displayName == "" {
			displayName = pathBaseName(targetPath)
		}
		existingAll, err := listProjectsTx(ctx, tx, true)
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		iconKind, iconValue, badgeColor := AssignDefaultAppearance(displayName, existingAll)
		manualOrder := len(existingAll)
		proj = Project{
			ID:          newID("proj"),
			DisplayName: displayName,
			Kind:        projKind,
			IconKind:    iconKind,
			IconValue:   iconValue,
			BadgeColor:  badgeColor,
			ManualOrder: manualOrder,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO projects
			 (id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			proj.ID, proj.DisplayName, proj.Kind, proj.IconKind, proj.IconValue,
			proj.BadgeColor, proj.ManualOrder, proj.CreatedAt, proj.UpdatedAt,
		); err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
	} else {
		existingProj, err := getProjectTx(ctx, tx, strings.TrimSpace(req.ProjectID))
		if err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		proj = existingProj
		var bindCount int
		if err := tx.QueryRowContext(
			ctx,
			`SELECT COUNT(*) FROM project_host_setups WHERE project_id = ? AND env_id = ?`,
			proj.ID, env.ID,
		).Scan(&bindCount); err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		if bindCount > 0 {
			return rpcv1.ProjectAddResult{}, fmt.Errorf(
				"%w: project %s is already bound to environment %s", ErrConflict, proj.ID, env.ID,
			)
		}
	}

	setup := ProjectHostSetup{
		ID:             newID("hs"),
		ProjectID:      proj.ID,
		EnvID:          env.ID,
		RootPath:       targetPath,
		DefaultBaseRef: defaultBaseRef,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO project_host_setups
		 (id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, '', ?, ?)`,
		setup.ID, setup.ProjectID, setup.EnvID, setup.RootPath, setup.DefaultBaseRef, setup.CreatedAt, setup.UpdatedAt,
	); err != nil {
		return rpcv1.ProjectAddResult{}, err
	}

	mainWS := Workspace{
		ID:             newID("ws"),
		ProjectID:      proj.ID,
		HostSetupID:    setup.ID,
		EnvID:          env.ID,
		Path:           targetPath,
		Branch:         mainBranch,
		IsMain:         true,
		LastActivityAt: now,
		CreatedAt:      now,
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO workspaces
		 (id, project_id, host_setup_id, env_id, path, branch, is_main, display_name, pinned, unread, note, last_activity_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, 1, '', 0, 0, '', ?, ?)`,
		mainWS.ID, mainWS.ProjectID, mainWS.HostSetupID, mainWS.EnvID,
		mainWS.Path, mainWS.Branch, mainWS.LastActivityAt, mainWS.CreatedAt,
	); err != nil {
		return rpcv1.ProjectAddResult{}, err
	}

	workspaces := []Workspace{mainWS}
	for _, wt := range discoveredWTs {
		if wt.Bare || wt.Path == "" || sameEnvPath(env, wt.Path, targetPath) {
			continue
		}
		linked := Workspace{
			ID:             newID("ws"),
			ProjectID:      proj.ID,
			HostSetupID:    setup.ID,
			EnvID:          env.ID,
			Path:           wt.Path,
			Branch:         wt.Branch,
			IsMain:         false,
			LastActivityAt: now,
			CreatedAt:      now,
		}
		if _, err := tx.ExecContext(
			ctx,
			`INSERT INTO workspaces
			 (id, project_id, host_setup_id, env_id, path, branch, is_main, display_name, pinned, unread, note, last_activity_at, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, 0, '', 0, 0, '', ?, ?)`,
			linked.ID, linked.ProjectID, linked.HostSetupID, linked.EnvID,
			linked.Path, linked.Branch, linked.LastActivityAt, linked.CreatedAt,
		); err != nil {
			return rpcv1.ProjectAddResult{}, err
		}
		workspaces = append(workspaces, linked)
	}

	if err := tx.Commit(); err != nil {
		return rpcv1.ProjectAddResult{}, err
	}
	committed = true

	return rpcv1.ProjectAddResult{
		Project:       proj,
		HostSetup:     setup,
		MainWorkspace: mainWS,
		Workspaces:    workspaces,
	}, nil
}

// UpdateProject modifies project presentation/order/hidden state and optionally
// rescans external Git worktrees across all bound host setups.
func (s *Service) UpdateProject(ctx context.Context, req rpcv1.ProjectUpdateParams) (Project, error) {
	projID := strings.TrimSpace(req.ProjectID)
	if projID == "" {
		return Project{}, fmt.Errorf("%w: project_id is required", ErrInvalidArgument)
	}
	cur, err := s.getProject(ctx, projID)
	if err != nil {
		return Project{}, err
	}
	if req.DisplayName != nil {
		name := strings.TrimSpace(*req.DisplayName)
		if name == "" {
			return Project{}, fmt.Errorf("%w: display_name cannot be empty", ErrInvalidArgument)
		}
		cur.DisplayName = name
	}
	if req.IconKind != nil {
		ik := strings.TrimSpace(*req.IconKind)
		switch ik {
		case IconKindLetters, IconKindLucide, IconKindEmoji, IconKindImage:
			cur.IconKind = ik
		default:
			return Project{}, fmt.Errorf("%w: invalid icon_kind %q", ErrInvalidArgument, ik)
		}
	}
	if req.IconValue != nil {
		cur.IconValue = strings.TrimSpace(*req.IconValue)
	}
	if req.BadgeColor != nil {
		if strings.TrimSpace(*req.BadgeColor) == "" {
			cur.BadgeColor = ""
		} else {
			norm, ok := NormalizeHexColor(*req.BadgeColor)
			if !ok {
				return Project{}, fmt.Errorf("%w: invalid badge_color %q", ErrInvalidArgument, *req.BadgeColor)
			}
			cur.BadgeColor = norm
		}
	}
	if req.ManualOrder != nil {
		cur.ManualOrder = *req.ManualOrder
	}
	if req.Hidden != nil {
		if *req.Hidden {
			ts := s.nowISO()
			cur.HiddenAt = &ts
		} else {
			cur.HiddenAt = nil
		}
	}
	cur.UpdatedAt = s.nowISO()

	var hiddenVal any
	if cur.HiddenAt != nil {
		hiddenVal = *cur.HiddenAt
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE projects
		 SET display_name = ?, icon_kind = ?, icon_value = ?, badge_color = ?,
		     manual_order = ?, hidden_at = ?, updated_at = ?
		 WHERE id = ?`,
		cur.DisplayName, cur.IconKind, cur.IconValue, cur.BadgeColor,
		cur.ManualOrder, hiddenVal, cur.UpdatedAt, cur.ID,
	); err != nil {
		return Project{}, err
	}

	if req.RescanWorktrees && cur.Kind == ProjectKindGit {
		if err := s.rescanProjectWorktrees(ctx, cur.ID); err != nil {
			return Project{}, err
		}
	}
	return cur, nil
}

// RemoveProject deletes a project record from SQLite without touching files on disk.
func (s *Service) RemoveProject(ctx context.Context, req rpcv1.ProjectRemoveParams) (rpcv1.ProjectRemoveResult, error) {
	projID := strings.TrimSpace(req.ProjectID)
	if projID == "" {
		return rpcv1.ProjectRemoveResult{}, fmt.Errorf("%w: project_id is required", ErrInvalidArgument)
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, projID)
	if err != nil {
		return rpcv1.ProjectRemoveResult{}, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return rpcv1.ProjectRemoveResult{}, err
	}
	if affected == 0 {
		return rpcv1.ProjectRemoveResult{}, fmt.Errorf("%w: project %q", ErrNotFound, projID)
	}
	return rpcv1.ProjectRemoveResult{OK: true, ProjectID: projID}, nil
}

// ListWorkspaceBranches returns the default base branch and local branches for
// a project's host setup (or an empty list for plain folder projects).
func (s *Service) ListWorkspaceBranches(
	ctx context.Context,
	req rpcv1.WorkspaceBranchesParams,
) (rpcv1.WorkspaceBranchesResult, error) {
	proj, setup, env, err := s.resolveProjectHostSetup(ctx, req.ProjectID, req.EnvID)
	if err != nil {
		return rpcv1.WorkspaceBranchesResult{}, err
	}
	out := rpcv1.WorkspaceBranchesResult{
		ProjectID:     proj.ID,
		EnvID:         env.ID,
		HostSetupID:   setup.ID,
		RootPath:      setup.RootPath,
		DefaultBranch: setup.DefaultBaseRef,
	}
	if proj.Kind != ProjectKindGit {
		return out, nil
	}
	gitSvc, err := s.gitServiceForEnv(env)
	if err != nil {
		return rpcv1.WorkspaceBranchesResult{}, err
	}
	br, err := gitSvc.ListBranches(ctx, setup.RootPath)
	if err != nil {
		return rpcv1.WorkspaceBranchesResult{}, err
	}
	out.Current = br.Current
	out.Branches = br.Branches
	if br.DefaultBranch != "" {
		out.DefaultBranch = br.DefaultBranch
	}
	return out, nil
}

func (s *Service) CreateWorkspace(ctx context.Context, req rpcv1.WorkspaceCreateParams) (Workspace, error) {
	proj, setup, env, err := s.resolveProjectHostSetup(ctx, req.ProjectID, req.EnvID)
	if err != nil {
		return Workspace{}, err
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode == "" {
		if proj.Kind == ProjectKindFolder {
			mode = WorkspaceModeFolderInstance
		} else {
			mode = WorkspaceModeUseMain
		}
	}
	now := s.nowISO()

	switch mode {
	case WorkspaceModeUseMain:
		if existing, ok, err := s.findMainWorkspace(ctx, setup.ID); err != nil {
			return Workspace{}, err
		} else if ok {
			_, _ = s.db.ExecContext(ctx, `UPDATE workspaces SET last_activity_at = ?, archived_at = NULL WHERE id = ?`, now, existing.ID)
			existing.LastActivityAt = now
			existing.ArchivedAt = nil
			return existing, nil
		}
		branch := setup.DefaultBaseRef
		if proj.Kind == ProjectKindGit {
			if gitSvc, gErr := s.gitServiceForEnv(env); gErr == nil {
				if insp, iErr := gitSvc.InspectRepo(ctx, setup.RootPath); iErr == nil && insp.Branch != "" {
					branch = insp.Branch
				}
			}
		} else {
			branch = ""
		}
		return s.insertWorkspace(ctx, Workspace{
			ID:             newID("ws"),
			ProjectID:      proj.ID,
			HostSetupID:    setup.ID,
			EnvID:          env.ID,
			Path:           setup.RootPath,
			Branch:         branch,
			IsMain:         true,
			DisplayName:    strings.TrimSpace(req.Name),
			LastActivityAt: now,
			CreatedAt:      now,
		})

	case WorkspaceModeFolderInstance:
		wsPath := setup.RootPath
		if strings.TrimSpace(req.Path) != "" {
			norm, err := normalizeEnvPath(env, req.Path)
			if err != nil {
				return Workspace{}, err
			}
			exists, err := s.dirExistsForEnv(ctx, env, norm)
			if err != nil {
				return Workspace{}, err
			}
			if !exists {
				return Workspace{}, fmt.Errorf("%w: directory %q does not exist", ErrNotFound, norm)
			}
			wsPath = norm
		}
		return s.insertWorkspace(ctx, Workspace{
			ID:             newID("ws"),
			ProjectID:      proj.ID,
			HostSetupID:    setup.ID,
			EnvID:          env.ID,
			Path:           wsPath,
			Branch:         "",
			IsMain:         false,
			DisplayName:    strings.TrimSpace(req.Name),
			LastActivityAt: now,
			CreatedAt:      now,
		})

	case WorkspaceModeNewWorktree:
		if proj.Kind != ProjectKindGit {
			return Workspace{}, fmt.Errorf("%w: cannot create git worktree for folder project %s", ErrNotGitRepo, proj.ID)
		}
		gitSvc, err := s.gitServiceForEnv(env)
		if err != nil {
			return Workspace{}, err
		}
		name := strings.TrimSpace(req.Name)
		wtSlug := slugify(name)
		if name == "" {
			wtSlug = "wt-" + shortRandHex(3)
			name = wtSlug
		}
		branch := strings.TrimSpace(req.BranchOverride)
		if branch == "" {
			branch = wtSlug
		}
		if err := wsgit.ValidateRef(branch); err != nil {
			return Workspace{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		baseRef := strings.TrimSpace(req.BaseRef)
		if baseRef == "" {
			baseRef = setup.DefaultBaseRef
		}
		if baseRef != "" {
			if err := wsgit.ValidateRef(baseRef); err != nil {
				return Workspace{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
			}
		}

		wtPath, err := s.resolveWorktreeTargetPath(env, setup, proj.DisplayName, wtSlug, req.Path)
		if err != nil {
			return Workspace{}, err
		}
		if err := s.mkdirForEnv(ctx, env, envParentDir(env, wtPath)); err != nil {
			return Workspace{}, err
		}
		created, err := gitSvc.AddWorktree(ctx, setup.RootPath, wsgit.AddWorktreeOptions{
			Path:         wtPath,
			Branch:       branch,
			BaseRef:      baseRef,
			CreateBranch: true,
		})
		if err != nil {
			return Workspace{}, err
		}
		return s.insertWorkspace(ctx, Workspace{
			ID:             newID("ws"),
			ProjectID:      proj.ID,
			HostSetupID:    setup.ID,
			EnvID:          env.ID,
			Path:           created.Path,
			Branch:         branch,
			IsMain:         false,
			DisplayName:    name,
			LastActivityAt: now,
			CreatedAt:      now,
		})

	case WorkspaceModeReuseBranch:
		if proj.Kind != ProjectKindGit {
			return Workspace{}, fmt.Errorf("%w: cannot reuse branch for folder project %s", ErrNotGitRepo, proj.ID)
		}
		branch := firstNonEmpty(req.BranchOverride, req.BaseRef, req.Name)
		if branch == "" {
			return Workspace{}, fmt.Errorf("%w: branch name is required for reuse_branch", ErrInvalidArgument)
		}
		if err := wsgit.ValidateRef(branch); err != nil {
			return Workspace{}, fmt.Errorf("%w: %v", ErrInvalidArgument, err)
		}
		if existing, ok, err := s.findWorkspaceByBranch(ctx, setup.ID, branch); err != nil {
			return Workspace{}, err
		} else if ok {
			_, _ = s.db.ExecContext(ctx, `UPDATE workspaces SET last_activity_at = ?, archived_at = NULL WHERE id = ?`, now, existing.ID)
			existing.LastActivityAt = now
			existing.ArchivedAt = nil
			return existing, nil
		}
		gitSvc, err := s.gitServiceForEnv(env)
		if err != nil {
			return Workspace{}, err
		}
		if wts, wtErr := gitSvc.ListWorktrees(ctx, setup.RootPath); wtErr == nil {
			for _, wt := range wts {
				if !wt.Bare && wt.Branch == branch {
					return s.insertWorkspace(ctx, Workspace{
						ID:             newID("ws"),
						ProjectID:      proj.ID,
						HostSetupID:    setup.ID,
						EnvID:          env.ID,
						Path:           wt.Path,
						Branch:         wt.Branch,
						IsMain:         wt.IsMain,
						DisplayName:    strings.TrimSpace(req.Name),
						LastActivityAt: now,
						CreatedAt:      now,
					})
				}
			}
		}
		wtSlug := slugify(firstNonEmpty(req.Name, branch))
		wtPath, err := s.resolveWorktreeTargetPath(env, setup, proj.DisplayName, wtSlug, req.Path)
		if err != nil {
			return Workspace{}, err
		}
		if err := s.mkdirForEnv(ctx, env, envParentDir(env, wtPath)); err != nil {
			return Workspace{}, err
		}
		created, err := gitSvc.AddWorktree(ctx, setup.RootPath, wsgit.AddWorktreeOptions{
			Path:         wtPath,
			Branch:       branch,
			CreateBranch: false,
		})
		if err != nil {
			return Workspace{}, err
		}
		return s.insertWorkspace(ctx, Workspace{
			ID:             newID("ws"),
			ProjectID:      proj.ID,
			HostSetupID:    setup.ID,
			EnvID:          env.ID,
			Path:           created.Path,
			Branch:         branch,
			IsMain:         false,
			DisplayName:    strings.TrimSpace(req.Name),
			LastActivityAt: now,
			CreatedAt:      now,
		})

	default:
		return Workspace{}, fmt.Errorf("%w: unsupported workspace mode %q", ErrInvalidArgument, req.Mode)
	}
}

func (s *Service) UpdateWorkspace(ctx context.Context, req rpcv1.WorkspaceUpdateParams) (Workspace, error) {
	wsID := strings.TrimSpace(req.WorkspaceID)
	if wsID == "" {
		return Workspace{}, fmt.Errorf("%w: workspace_id is required", ErrInvalidArgument)
	}
	cur, err := s.getWorkspace(ctx, wsID)
	if err != nil {
		return Workspace{}, err
	}
	if req.DisplayName != nil {
		cur.DisplayName = strings.TrimSpace(*req.DisplayName)
	}
	if req.Pinned != nil {
		cur.Pinned = *req.Pinned
	}
	if req.Unread != nil {
		cur.Unread = *req.Unread
	}
	if req.Note != nil {
		cur.Note = *req.Note
	}
	if req.TouchActivity {
		cur.LastActivityAt = s.nowISO()
	}
	if req.Archived != nil {
		if *req.Archived {
			ts := s.nowISO()
			cur.ArchivedAt = &ts
		} else {
			cur.ArchivedAt = nil
		}
	}

	var archivedVal any
	if cur.ArchivedAt != nil {
		archivedVal = *cur.ArchivedAt
	}
	if _, err := s.db.ExecContext(
		ctx,
		`UPDATE workspaces
		 SET display_name = ?, pinned = ?, unread = ?, note = ?, last_activity_at = ?, archived_at = ?
		 WHERE id = ?`,
		cur.DisplayName, boolToInt(cur.Pinned), boolToInt(cur.Unread),
		cur.Note, cur.LastActivityAt, archivedVal, cur.ID,
	); err != nil {
		return Workspace{}, err
	}
	return cur, nil
}

func (s *Service) RemoveWorkspace(
	ctx context.Context,
	req rpcv1.WorkspaceRemoveParams,
) (rpcv1.WorkspaceRemoveResult, error) {
	wsID := strings.TrimSpace(req.WorkspaceID)
	if wsID == "" {
		return rpcv1.WorkspaceRemoveResult{}, fmt.Errorf("%w: workspace_id is required", ErrInvalidArgument)
	}
	ws, err := s.getWorkspace(ctx, wsID)
	if err != nil {
		return rpcv1.WorkspaceRemoveResult{}, err
	}
	if req.RemoveWorktree {
		if ws.IsMain {
			return rpcv1.WorkspaceRemoveResult{}, fmt.Errorf("%w: cannot remove main repository worktree from disk", ErrInvalidArgument)
		}
		setup, err := s.getHostSetup(ctx, ws.HostSetupID)
		if err != nil {
			return rpcv1.WorkspaceRemoveResult{}, err
		}
		env, err := s.resolveEnvironment(ctx, ws.EnvID)
		if err != nil {
			return rpcv1.WorkspaceRemoveResult{}, err
		}
		gitSvc, err := s.gitServiceForEnv(env)
		if err != nil {
			return rpcv1.WorkspaceRemoveResult{}, err
		}
		if err := gitSvc.RemoveWorktree(ctx, setup.RootPath, ws.Path, req.Force); err != nil {
			return rpcv1.WorkspaceRemoveResult{}, err
		}
	}
	if _, err := s.db.ExecContext(ctx, `DELETE FROM workspaces WHERE id = ?`, wsID); err != nil {
		return rpcv1.WorkspaceRemoveResult{}, err
	}
	return rpcv1.WorkspaceRemoveResult{OK: true, WorkspaceID: wsID}, nil
}

func (s *Service) ensureLocalEnvironment(ctx context.Context) error {
	if s.localEnvEnsured.Load() {
		return nil
	}
	now := s.nowISO()
	_, err := s.db.ExecContext(
		ctx,
		`INSERT OR IGNORE INTO runtime_environments
		 (id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at)
		 VALUES (?, 'local', ?, '', '', 1, ?, ?)`,
		EnvLocalID, localEnvLabel(), now, now,
	)
	if err == nil {
		s.localEnvEnsured.Store(true)
	}
	return err
}

func wslEnvSignature(envs []Environment) string {
	var b strings.Builder
	for _, env := range envs {
		b.WriteString(env.ID)
		b.WriteByte('|')
		b.WriteString(env.Label)
		b.WriteByte('|')
		b.WriteString(env.WSLDistro)
		b.WriteByte('\n')
	}
	return b.String()
}

func (s *Service) discoverWSLCached(ctx context.Context, nowTime time.Time, nowISO string) ([]Environment, bool, error) {
	s.wslCacheMu.Lock()
	if s.wslCacheValid && nowTime.Sub(s.wslCacheAt) < wslDiscoveryCacheTTL {
		cached := s.wslCacheEnvs
		s.wslCacheMu.Unlock()
		return cached, false, nil
	}
	prevSig := s.wslSyncedSig
	s.wslCacheMu.Unlock()

	discovered, err := DiscoverWSLEnvironments(ctx, s.wslProbe, nowISO)
	if err != nil {
		return nil, false, err
	}
	sig := wslEnvSignature(discovered)
	needDBSync := sig != prevSig

	s.wslCacheMu.Lock()
	s.wslCacheEnvs = discovered
	s.wslCacheAt = nowTime
	s.wslCacheValid = true
	if !needDBSync {
		s.wslSyncedSig = sig
	}
	s.wslCacheMu.Unlock()
	return discovered, needDBSync, nil
}

func (s *Service) loadAndSyncEnvironments(ctx context.Context) ([]Environment, error) {
	if err := s.ensureLocalEnvironment(ctx); err != nil {
		return nil, err
	}
	nowTime := s.nowFn().UTC()
	now := formatTimestamp(nowTime)
	liveWSL := make(map[string]Environment)
	if discovered, needDBSync, err := s.discoverWSLCached(ctx, nowTime, now); err == nil {
		for _, env := range discovered {
			liveWSL[env.ID] = env
		}
		if needDBSync {
			allOK := true
			for _, env := range discovered {
				if _, werr := s.db.ExecContext(
					ctx,
					`INSERT INTO runtime_environments
					 (id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at)
					 VALUES (?, 'wsl', ?, ?, '', 1, ?, ?)
					 ON CONFLICT(id) DO UPDATE SET
					   label = excluded.label,
					   wsl_distro = excluded.wsl_distro,
					   updated_at = excluded.updated_at`,
					env.ID, env.Label, env.WSLDistro, now, now,
				); werr != nil {
					allOK = false
				}
			}
			if allOK {
				s.wslCacheMu.Lock()
				s.wslSyncedSig = wslEnvSignature(discovered)
				s.wslCacheMu.Unlock()
			}
		}
	}

	rows, err := s.readDB().QueryContext(
		ctx,
		`SELECT id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at
		 FROM runtime_environments`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Environment
	for rows.Next() {
		env, err := scanEnvironment(rows)
		if err != nil {
			return nil, err
		}
		if live, ok := liveWSL[env.ID]; ok {
			env.WSLState = live.WSLState
			env.WSLDefault = live.WSLDefault
		}
		out = append(out, env)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool {
		ri, rj := envSortRank(out[i].Kind), envSortRank(out[j].Kind)
		if ri != rj {
			return ri < rj
		}
		if out[i].WSLDefault != out[j].WSLDefault {
			return out[i].WSLDefault
		}
		return strings.ToLower(out[i].Label) < strings.ToLower(out[j].Label)
	})
	return out, nil
}

func (s *Service) resolveEnvironment(ctx context.Context, rawEnvID string) (Environment, error) {
	envID := strings.TrimSpace(rawEnvID)
	if envID == "" {
		envID = EnvLocalID
	}
	env, err := s.getEnvironment(ctx, envID)
	if err == nil {
		return env, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return Environment{}, err
	}
	if _, ok := ParseWSLEnvID(envID); ok {
		_, _ = s.loadAndSyncEnvironments(ctx)
		return s.getEnvironment(ctx, envID)
	}
	return Environment{}, err
}

func (s *Service) getEnvironment(ctx context.Context, envID string) (Environment, error) {
	row := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, kind, label, wsl_distro, ssh_config_json, auto_discovered, created_at, updated_at
		 FROM runtime_environments WHERE id = ?`,
		envID,
	)
	env, err := scanEnvironment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Environment{}, fmt.Errorf("%w: environment %q", ErrNotFound, envID)
	}
	return env, err
}

func (s *Service) listProjects(ctx context.Context, includeHidden bool) ([]Project, error) {
	query := `SELECT id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, hidden_at, created_at, updated_at
		FROM projects`
	if !includeHidden {
		query += ` WHERE hidden_at IS NULL`
	}
	query += ` ORDER BY manual_order ASC, created_at ASC, id ASC`
	rows, err := s.readDB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func listProjectsTx(ctx context.Context, tx *sql.Tx, includeHidden bool) ([]Project, error) {
	query := `SELECT id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, hidden_at, created_at, updated_at
		FROM projects`
	if !includeHidden {
		query += ` WHERE hidden_at IS NULL`
	}
	query += ` ORDER BY manual_order ASC, created_at ASC, id ASC`
	rows, err := tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanProjects(rows)
}

func (s *Service) getProject(ctx context.Context, projectID string) (Project, error) {
	row := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, hidden_at, created_at, updated_at
		 FROM projects WHERE id = ?`,
		projectID,
	)
	proj, err := scanProjectRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("%w: project %q", ErrNotFound, projectID)
	}
	return proj, err
}

func getProjectTx(ctx context.Context, tx *sql.Tx, projectID string) (Project, error) {
	row := tx.QueryRowContext(
		ctx,
		`SELECT id, display_name, kind, icon_kind, icon_value, badge_color, manual_order, hidden_at, created_at, updated_at
		 FROM projects WHERE id = ?`,
		projectID,
	)
	proj, err := scanProjectRow(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, fmt.Errorf("%w: project %q", ErrNotFound, projectID)
	}
	return proj, err
}

func (s *Service) listHostSetups(ctx context.Context, visibleProjects map[string]struct{}) ([]ProjectHostSetup, error) {
	rows, err := s.readDB().QueryContext(
		ctx,
		`SELECT id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at
		 FROM project_host_setups ORDER BY created_at ASC, id ASC`,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ProjectHostSetup
	for rows.Next() {
		var hs ProjectHostSetup
		if err := rows.Scan(
			&hs.ID, &hs.ProjectID, &hs.EnvID, &hs.RootPath,
			&hs.DefaultBaseRef, &hs.WorktreeBasePath, &hs.CreatedAt, &hs.UpdatedAt,
		); err != nil {
			return nil, err
		}
		if visibleProjects != nil {
			if _, ok := visibleProjects[hs.ProjectID]; !ok {
				continue
			}
		}
		out = append(out, hs)
	}
	return out, rows.Err()
}

func (s *Service) getHostSetup(ctx context.Context, setupID string) (ProjectHostSetup, error) {
	var hs ProjectHostSetup
	err := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at
		 FROM project_host_setups WHERE id = ?`,
		setupID,
	).Scan(
		&hs.ID, &hs.ProjectID, &hs.EnvID, &hs.RootPath,
		&hs.DefaultBaseRef, &hs.WorktreeBasePath, &hs.CreatedAt, &hs.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return ProjectHostSetup{}, fmt.Errorf("%w: host setup %q", ErrNotFound, setupID)
	}
	return hs, err
}

func (s *Service) resolveProjectHostSetup(
	ctx context.Context,
	projectID, envID string,
) (Project, ProjectHostSetup, Environment, error) {
	pid := strings.TrimSpace(projectID)
	if pid == "" {
		return Project{}, ProjectHostSetup{}, Environment{}, fmt.Errorf("%w: project_id is required", ErrInvalidArgument)
	}
	proj, err := s.getProject(ctx, pid)
	if err != nil {
		return Project{}, ProjectHostSetup{}, Environment{}, err
	}
	eid := strings.TrimSpace(envID)
	var row *sql.Row
	if eid != "" {
		row = s.readDB().QueryRowContext(
			ctx,
			`SELECT id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at
			 FROM project_host_setups WHERE project_id = ? AND env_id = ?`,
			pid, eid,
		)
	} else {
		row = s.readDB().QueryRowContext(
			ctx,
			`SELECT id, project_id, env_id, root_path, default_base_ref, worktree_base_path, created_at, updated_at
			 FROM project_host_setups WHERE project_id = ? ORDER BY created_at ASC, id ASC LIMIT 1`,
			pid,
		)
	}
	var hs ProjectHostSetup
	if err := row.Scan(
		&hs.ID, &hs.ProjectID, &hs.EnvID, &hs.RootPath,
		&hs.DefaultBaseRef, &hs.WorktreeBasePath, &hs.CreatedAt, &hs.UpdatedAt,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Project{}, ProjectHostSetup{}, Environment{}, fmt.Errorf(
				"%w: host setup for project %q env %q", ErrNotFound, pid, eid,
			)
		}
		return Project{}, ProjectHostSetup{}, Environment{}, err
	}
	env, err := s.resolveEnvironment(ctx, hs.EnvID)
	if err != nil {
		return Project{}, ProjectHostSetup{}, Environment{}, err
	}
	return proj, hs, env, nil
}

func (s *Service) listWorkspaces(
	ctx context.Context,
	visibleProjects map[string]struct{},
	includeArchived bool,
) ([]Workspace, error) {
	query := `SELECT id, project_id, host_setup_id, env_id, path, branch, is_main, display_name,
		       pinned, unread, note, last_activity_at, created_at, archived_at
		FROM workspaces`
	if !includeArchived {
		query += ` WHERE archived_at IS NULL`
	}
	query += ` ORDER BY pinned DESC, is_main DESC, last_activity_at DESC, created_at ASC`
	rows, err := s.readDB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Workspace
	for rows.Next() {
		ws, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		if visibleProjects != nil {
			if _, ok := visibleProjects[ws.ProjectID]; !ok {
				continue
			}
		}
		out = append(out, ws)
	}
	return out, rows.Err()
}

func (s *Service) getWorkspace(ctx context.Context, workspaceID string) (Workspace, error) {
	row := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, project_id, host_setup_id, env_id, path, branch, is_main, display_name,
		        pinned, unread, note, last_activity_at, created_at, archived_at
		 FROM workspaces WHERE id = ?`,
		workspaceID,
	)
	ws, err := scanWorkspace(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, fmt.Errorf("%w: workspace %q", ErrNotFound, workspaceID)
	}
	return ws, err
}

func (s *Service) insertWorkspace(ctx context.Context, ws Workspace) (Workspace, error) {
	if _, err := s.db.ExecContext(
		ctx,
		`INSERT INTO workspaces
		 (id, project_id, host_setup_id, env_id, path, branch, is_main, display_name,
		  pinned, unread, note, last_activity_at, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ws.ID, ws.ProjectID, ws.HostSetupID, ws.EnvID, ws.Path, ws.Branch,
		boolToInt(ws.IsMain), ws.DisplayName, boolToInt(ws.Pinned), boolToInt(ws.Unread),
		ws.Note, ws.LastActivityAt, ws.CreatedAt,
	); err != nil {
		return Workspace{}, err
	}
	return ws, nil
}

func (s *Service) findMainWorkspace(ctx context.Context, hostSetupID string) (Workspace, bool, error) {
	row := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, project_id, host_setup_id, env_id, path, branch, is_main, display_name,
		        pinned, unread, note, last_activity_at, created_at, archived_at
		 FROM workspaces WHERE host_setup_id = ? AND is_main = 1 LIMIT 1`,
		hostSetupID,
	)
	ws, err := scanWorkspace(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, nil
	}
	if err != nil {
		return Workspace{}, false, err
	}
	return ws, true, nil
}

func (s *Service) findWorkspaceByBranch(ctx context.Context, hostSetupID, branch string) (Workspace, bool, error) {
	row := s.readDB().QueryRowContext(
		ctx,
		`SELECT id, project_id, host_setup_id, env_id, path, branch, is_main, display_name,
		        pinned, unread, note, last_activity_at, created_at, archived_at
		 FROM workspaces WHERE host_setup_id = ? AND branch = ? AND archived_at IS NULL LIMIT 1`,
		hostSetupID, branch,
	)
	ws, err := scanWorkspace(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, false, nil
	}
	if err != nil {
		return Workspace{}, false, err
	}
	return ws, true, nil
}

func (s *Service) attachChatSessions(ctx context.Context, workspaces []Workspace) error {
	if len(workspaces) == 0 {
		return nil
	}
	wsIndex := make(map[string]int, len(workspaces))
	for i, ws := range workspaces {
		wsIndex[ws.ID] = i
	}
	rows, err := s.readDB().QueryContext(
		ctx,
		`SELECT
			cs.id,
			cs.workspace_id,
			cs.env_id,
			cs.provider_kind,
			cs.title,
			COALESCE(NULLIF(st.last_activity_at, ''), cs.updated_at) AS activity_at,
			COALESCE(st.active_turn_item_id, '') AS active_turn_item_id,
			EXISTS(
				SELECT 1 FROM chat_items ci
				WHERE ci.session_id = cs.id
				  AND ci.epoch = COALESCE(st.epoch, '')
				  AND ci.kind IN ('approval', 'question')
				  AND ci.lifecycle_state = 'pending'
			) AS has_pending_approval,
			CASE
				WHEN COALESCE(st.active_turn_item_id, '') <> '' THEN ''
				ELSE COALESCE((
					SELECT ci.lifecycle_state FROM chat_items ci
					WHERE ci.session_id = cs.id
					  AND ci.epoch = COALESCE(st.epoch, '')
					  AND (ci.kind IN ('turn', 'status') OR (ci.kind = 'message' AND ci.role = 'assistant'))
					  AND ci.lifecycle_state <> ''
					ORDER BY ci.ordinal DESC
					LIMIT 1
				), '')
			END AS last_turn_state
		FROM chat_sessions cs
		LEFT JOIN chat_state st ON st.session_id = cs.id
		WHERE cs.closed_at IS NULL
		  AND cs.workspace_id <> ''
		ORDER BY activity_at DESC, cs.id ASC`,
	)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			sum                ChatSessionSummary
			activeTurnID       string
			hasPendingApproval int
			lastTurnState      string
		)
		if err := rows.Scan(
			&sum.SessionID, &sum.WorkspaceID, &sum.EnvID, &sum.Agent, &sum.Title,
			&sum.UpdatedAt, &activeTurnID, &hasPendingApproval, &lastTurnState,
		); err != nil {
			return err
		}
		idx, ok := wsIndex[sum.WorkspaceID]
		if !ok {
			continue
		}
		sum.Status = deriveChatSessionStatus(hasPendingApproval != 0, activeTurnID, lastTurnState)
		if workspaces[idx].Unread &&
			(sum.Status == "completed" || sum.Status == "failed" || sum.Status == "needs_approval") {
			sum.Unread = true
		}
		workspaces[idx].ChatSessions = append(workspaces[idx].ChatSessions, sum)
	}
	return rows.Err()
}

func deriveChatSessionStatus(hasPendingApproval bool, activeTurnID, lastTurnState string) string {
	switch {
	case hasPendingApproval:
		return "needs_approval"
	case strings.TrimSpace(activeTurnID) != "" || lastTurnState == "running":
		return "running"
	case lastTurnState == "failed":
		return "failed"
	case lastTurnState == "completed":
		return "completed"
	default:
		return "idle"
	}
}

func (s *Service) rescanProjectWorktrees(ctx context.Context, projectID string) error {
	setups, err := s.listHostSetups(ctx, map[string]struct{}{projectID: {}})
	if err != nil {
		return err
	}
	existingWS, err := s.listWorkspaces(ctx, map[string]struct{}{projectID: {}}, true)
	if err != nil {
		return err
	}
	now := s.nowISO()
	for _, setup := range setups {
		env, err := s.resolveEnvironment(ctx, setup.EnvID)
		if err != nil {
			continue
		}
		gitSvc, err := s.gitServiceForEnv(env)
		if err != nil {
			continue
		}
		wts, err := gitSvc.ListWorktrees(ctx, setup.RootPath)
		if err != nil {
			continue
		}
		for _, wt := range wts {
			if wt.Bare || wt.Path == "" {
				continue
			}
			alreadyTracked := false
			for _, cur := range existingWS {
				if cur.HostSetupID == setup.ID && sameEnvPath(env, cur.Path, wt.Path) {
					alreadyTracked = true
					break
				}
			}
			if alreadyTracked {
				continue
			}
			added, err := s.insertWorkspace(ctx, Workspace{
				ID:             newID("ws"),
				ProjectID:      projectID,
				HostSetupID:    setup.ID,
				EnvID:          env.ID,
				Path:           wt.Path,
				Branch:         wt.Branch,
				IsMain:         wt.IsMain,
				LastActivityAt: now,
				CreatedAt:      now,
			})
			if err != nil {
				return err
			}
			existingWS = append(existingWS, added)
		}
	}
	return nil
}

func (s *Service) findExistingProjectByEnvPath(ctx context.Context, env Environment, rootPath string) (string, bool) {
	rows, err := s.readDB().QueryContext(
		ctx,
		`SELECT project_id, root_path FROM project_host_setups WHERE env_id = ?`,
		env.ID,
	)
	if err != nil {
		return "", false
	}
	defer rows.Close()
	for rows.Next() {
		var pid, existingPath string
		if err := rows.Scan(&pid, &existingPath); err != nil {
			continue
		}
		if sameEnvPath(env, existingPath, rootPath) {
			return pid, true
		}
	}
	return "", false
}

func (s *Service) resolveWorktreeTargetPath(
	env Environment,
	setup ProjectHostSetup,
	projectName, wtSlug, explicitPath string,
) (string, error) {
	if strings.TrimSpace(explicitPath) != "" {
		return normalizeEnvPath(env, explicitPath)
	}
	if strings.TrimSpace(setup.WorktreeBasePath) != "" {
		return joinEnvChildDir(env, setup.WorktreeBasePath, wtSlug)
	}
	if env.Kind == EnvKindLocal && s.dataDir != "" {
		projFolder := slugify(projectName)
		if len(setup.ProjectID) >= 6 {
			projFolder += "-" + setup.ProjectID[len(setup.ProjectID)-6:]
		}
		base, err := joinEnvChildDir(env, s.dataDir, "workspaces")
		if err != nil {
			return "", err
		}
		projDir, err := joinEnvChildDir(env, base, projFolder)
		if err != nil {
			return "", err
		}
		return joinEnvChildDir(env, projDir, wtSlug)
	}
	siblingBase, err := joinEnvChildDir(env, envParentDir(env, setup.RootPath), pathBaseName(setup.RootPath)+"-worktrees")
	if err != nil {
		return "", err
	}
	return joinEnvChildDir(env, siblingBase, wtSlug)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanEnvironment(sc rowScanner) (Environment, error) {
	var (
		env         Environment
		sshJSON     string
		autoDiscInt int
	)
	if err := sc.Scan(
		&env.ID, &env.Kind, &env.Label, &env.WSLDistro, &sshJSON,
		&autoDiscInt, &env.CreatedAt, &env.UpdatedAt,
	); err != nil {
		return Environment{}, err
	}
	env.AutoDiscovered = autoDiscInt != 0
	if strings.TrimSpace(sshJSON) != "" {
		var cfg SSHConfig
		if err := json.Unmarshal([]byte(sshJSON), &cfg); err == nil {
			env.SSHConfig = &cfg
		}
	}
	return env, nil
}

func scanProjectRow(sc rowScanner) (Project, error) {
	var (
		p        Project
		hiddenAt sql.NullString
	)
	if err := sc.Scan(
		&p.ID, &p.DisplayName, &p.Kind, &p.IconKind, &p.IconValue,
		&p.BadgeColor, &p.ManualOrder, &hiddenAt, &p.CreatedAt, &p.UpdatedAt,
	); err != nil {
		return Project{}, err
	}
	if hiddenAt.Valid && hiddenAt.String != "" {
		v := hiddenAt.String
		p.HiddenAt = &v
	}
	return p, nil
}

func scanProjects(rows *sql.Rows) ([]Project, error) {
	var out []Project
	for rows.Next() {
		p, err := scanProjectRow(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func scanWorkspace(sc rowScanner) (Workspace, error) {
	var (
		ws         Workspace
		isMainInt  int
		pinnedInt  int
		unreadInt  int
		archivedAt sql.NullString
	)
	if err := sc.Scan(
		&ws.ID, &ws.ProjectID, &ws.HostSetupID, &ws.EnvID, &ws.Path, &ws.Branch,
		&isMainInt, &ws.DisplayName, &pinnedInt, &unreadInt, &ws.Note,
		&ws.LastActivityAt, &ws.CreatedAt, &archivedAt,
	); err != nil {
		return Workspace{}, err
	}
	ws.IsMain = isMainInt != 0
	ws.Pinned = pinnedInt != 0
	ws.Unread = unreadInt != 0
	if archivedAt.Valid && archivedAt.String != "" {
		v := archivedAt.String
		ws.ArchivedAt = &v
	}
	return ws, nil
}

func (s *Service) nowISO() string {
	return formatTimestamp(s.nowFn().UTC())
}

func formatTimestamp(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000000000Z")
}

func localEnvLabel() string {
	switch runtime.GOOS {
	case "windows":
		return "Local Windows"
	case "darwin":
		return "Local macOS"
	default:
		return "Local Linux"
	}
}

func envSortRank(kind string) int {
	switch kind {
	case EnvKindLocal:
		return 0
	case EnvKindWSL:
		return 1
	default:
		return 2
	}
}

func newID(prefix string) string {
	return prefix + "-" + shortRandHex(8)
}

func shortRandHex(nBytes int) string {
	buf := make([]byte, nBytes)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func slugify(raw string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == '_' || r == '.' || r == '/' || r == ' ':
			if b.Len() > 0 && !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return "item-" + shortRandHex(3)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}
