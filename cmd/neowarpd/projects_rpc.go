package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/Rycen7822/NeoWarp/core/chat"
	"github.com/Rycen7822/NeoWarp/core/projects"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

func (d *Daemon) ensureProjectsService(ctx context.Context) (*projects.Service, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.projectsSvc != nil {
		return d.projectsSvc, nil
	}
	db, err := d.ensureLazyDBLocked(ctx)
	if err != nil {
		return nil, err
	}
	var readerDB *sql.DB
	if d.db != nil {
		readerDB, _ = d.db.ReaderDB()
	}
	svc, err := projects.New(ctx, projects.Options{
		DB:       db,
		ReaderDB: readerDB,
		DataDir:  d.cfg.DataDir,
	})
	if err != nil {
		return nil, err
	}
	d.projectsSvc = svc
	return svc, nil
}

func (d *Daemon) withProjectsService(
	ctx context.Context,
	fn func(*projects.Service) (any, error),
) (any, error) {
	svc, err := d.ensureProjectsService(ctx)
	if err != nil {
		return nil, err
	}
	res, err := fn(svc)
	if err != nil {
		return nil, mapProjectsError(err)
	}
	d.scheduleDBShrink(10 * time.Second)
	return res, nil
}

func rpcOptHandler[S, P, R any](
	withSvc func(context.Context, func(S) (any, error)) (any, error),
	fn func(S, context.Context, P) (R, error),
) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		var params P
		if err := decodeOptionalParams(raw, &params); err != nil {
			return nil, err
		}
		return withSvc(ctx, func(svc S) (any, error) {
			return fn(svc, ctx, params)
		})
	}
}

func (d *Daemon) registerProjectsMethods() {
	withProj := d.withProjectsService

	d.server.Register(rpcv1.MethodEnvList, d.handleEnvList)
	d.server.Register(rpcv1.MethodEnvSSHUpsert, rpcHandler(withProj, (*projects.Service).UpsertSSHEnvironment))
	d.server.Register(rpcv1.MethodEnvSSHDelete, rpcHandler(withProj, (*projects.Service).DeleteSSHEnvironment))
	d.server.Register(rpcv1.MethodEnvSSHImportConfig, rpcOptHandler(withProj, (*projects.Service).ImportSSHConfig))
	d.server.Register(rpcv1.MethodEnvBrowseDir, rpcOptHandler(withProj, (*projects.Service).BrowseDir))
	d.server.Register(rpcv1.MethodEnvFileOp, rpcHandler(withProj, (*projects.Service).EnvFileOp))

	d.server.Register(rpcv1.MethodProjectCatalog, rpcOptHandler(withProj, (*projects.Service).Catalog))
	d.server.Register(rpcv1.MethodProjectInspect, rpcHandler(withProj, (*projects.Service).InspectProject))
	d.server.Register(rpcv1.MethodProjectAdd, rpcHandler(withProj, (*projects.Service).AddProject))
	d.server.Register(rpcv1.MethodProjectUpdate, rpcHandler(withProj, (*projects.Service).UpdateProject))
	d.server.Register(rpcv1.MethodProjectRemove, d.handleProjectRemove)

	d.server.Register(rpcv1.MethodWorkspaceBranches, rpcHandler(withProj, (*projects.Service).ListWorkspaceBranches))
	d.server.Register(rpcv1.MethodWorkspaceCreate, rpcHandler(withProj, (*projects.Service).CreateWorkspace))
	d.server.Register(rpcv1.MethodWorkspaceUpdate, rpcHandler(withProj, (*projects.Service).UpdateWorkspace))
	d.server.Register(rpcv1.MethodWorkspaceRemove, d.handleWorkspaceRemove)
}

func (d *Daemon) handleProjectRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.ProjectRemoveParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withProjectsService(ctx, func(svc *projects.Service) (any, error) {
		return d.removeProjectSafely(ctx, svc, params)
	})
}

func (d *Daemon) removeProjectSafely(
	ctx context.Context,
	svc *projects.Service,
	params rpcv1.ProjectRemoveParams,
) (rpcv1.ProjectRemoveResult, error) {
	projID := strings.TrimSpace(params.ProjectID)
	if projID != "" {
		d.releaseProjectSessions(ctx, projID)
	}
	return svc.RemoveProject(ctx, params)
}

func (d *Daemon) releaseProjectSessions(ctx context.Context, projectID string) {
	d.svcMu.Lock()
	db := d.lazyDB
	d.svcMu.Unlock()
	if db == nil {
		return
	}
	rows, err := db.QueryContext(ctx, `SELECT id FROM workspaces WHERE project_id = ?`, projectID)
	if err != nil {
		return
	}
	var wsIDs []string
	for rows.Next() {
		var wsID string
		if rows.Scan(&wsID) == nil && strings.TrimSpace(wsID) != "" {
			wsIDs = append(wsIDs, strings.TrimSpace(wsID))
		}
	}
	_ = rows.Close()
	for _, wsID := range wsIDs {
		d.releaseWorkspaceSessions(ctx, wsID, false)
	}
}

func (d *Daemon) handleWorkspaceRemove(ctx context.Context, raw json.RawMessage) (any, error) {
	params, err := decodeParams[rpcv1.WorkspaceRemoveParams](raw)
	if err != nil {
		return nil, err
	}
	return d.withProjectsService(ctx, func(svc *projects.Service) (any, error) {
		return d.removeWorkspaceSafely(ctx, svc, params)
	})
}

func (d *Daemon) removeWorkspaceSafely(
	ctx context.Context,
	svc *projects.Service,
	params rpcv1.WorkspaceRemoveParams,
) (rpcv1.WorkspaceRemoveResult, error) {
	wsID := strings.TrimSpace(params.WorkspaceID)
	if wsID != "" {
		d.releaseWorkspaceSessions(ctx, wsID, params.RemoveWorktree)
	}
	return svc.RemoveWorkspace(ctx, params)
}

func (d *Daemon) releaseWorkspaceSessions(ctx context.Context, workspaceID string, removingWorktree bool) {
	d.svcMu.Lock()
	db := d.lazyDB
	chatSvc := d.chatSvc
	d.svcMu.Unlock()
	if db == nil {
		return
	}
	var wsPath string
	var isMain int
	if err := db.QueryRowContext(
		ctx, `SELECT path, is_main FROM workspaces WHERE id = ? LIMIT 1`, workspaceID,
	).Scan(&wsPath, &isMain); err != nil {
		return
	}
	if removingWorktree && isMain != 0 {
		return
	}
	rows, err := db.QueryContext(
		ctx, `SELECT id, workspace_id, workspace_dir FROM chat_sessions WHERE closed_at IS NULL`,
	)
	if err != nil {
		return
	}
	var toClose []string
	for rows.Next() {
		var sid, sessWSID, sessDir string
		if rows.Scan(&sid, &sessWSID, &sessDir) != nil {
			continue
		}
		if strings.TrimSpace(sessWSID) == workspaceID || pathWithinWorkspaceDir(sessDir, wsPath) {
			toClose = append(toClose, sid)
		}
	}
	_ = rows.Close()

	for _, sid := range toClose {
		if chatSvc != nil {
			_ = chatSvc.CloseSession(ctx, sid)
		} else {
			now := timeNowUTCFormat()
			_, _ = db.ExecContext(
				ctx, `UPDATE chat_sessions SET claim_status = 'closed', closed_at = ?, updated_at = ? WHERE id = ?`,
				now, now, sid,
			)
		}
		if d.mcpSrv != nil {
			d.mcpSrv.RevokeSession(sid)
		}
	}
}

func pathWithinWorkspaceDir(candidate, root string) bool {
	c := chat.NormalizeProjectKey(candidate)
	r := chat.NormalizeProjectKey(root)
	if c == "" || r == "" {
		return false
	}
	if runtime.GOOS == "windows" {
		c = strings.ToLower(c)
		r = strings.ToLower(r)
	}
	c = filepath.ToSlash(filepath.Clean(c))
	r = filepath.ToSlash(filepath.Clean(r))
	if c == r {
		return true
	}
	return strings.HasPrefix(c, strings.TrimRight(r, "/")+"/")
}

func (d *Daemon) handleEnvList(ctx context.Context, _ json.RawMessage) (any, error) {
	return d.withProjectsService(ctx, func(svc *projects.Service) (any, error) {
		return svc.ListEnvironments(ctx)
	})
}

func mapProjectsError(err error) error {
	switch {
	case errors.Is(err, projects.ErrNotFound):
		return &rpcv1.Error{Code: rpcv1.CodeNotFound, Message: err.Error()}
	case errors.Is(err, projects.ErrInvalidArgument),
		errors.Is(err, projects.ErrNotGitRepo),
		errors.Is(err, wsgit.ErrInvalidRoot),
		errors.Is(err, wsgit.ErrInvalidRef),
		errors.Is(err, wsgit.ErrInvalidPath),
		errors.Is(err, wsgit.ErrWSLDirectScanForbidden):
		return &rpcv1.Error{Code: rpcv1.CodeInvalidParams, Message: err.Error()}
	case errors.Is(err, projects.ErrConflict):
		return &rpcv1.Error{Code: rpcv1.CodeOperationConflict, Message: err.Error()}
	case errors.Is(err, projects.ErrForbiddenSSH):
		return &rpcv1.Error{Code: rpcv1.CodeCapabilityDenied, Message: err.Error()}
	default:
		return err
	}
}
