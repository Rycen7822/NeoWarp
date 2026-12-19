package main

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Rycen7822/NeoWarp/internal/ipc"
	"github.com/Rycen7822/NeoWarp/internal/projects"
	wsgit "github.com/Rycen7822/NeoWarp/internal/workspace/git"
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
	svc, err := projects.New(ctx, projects.Options{
		DB:      db,
		DataDir: d.cfg.DataDir,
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

	d.server.Register(rpcv1.MethodProjectCatalog, rpcOptHandler(withProj, (*projects.Service).Catalog))
	d.server.Register(rpcv1.MethodProjectInspect, rpcHandler(withProj, (*projects.Service).InspectProject))
	d.server.Register(rpcv1.MethodProjectAdd, rpcHandler(withProj, (*projects.Service).AddProject))
	d.server.Register(rpcv1.MethodProjectUpdate, rpcHandler(withProj, (*projects.Service).UpdateProject))
	d.server.Register(rpcv1.MethodProjectRemove, rpcHandler(withProj, (*projects.Service).RemoveProject))

	d.server.Register(rpcv1.MethodWorkspaceBranches, rpcHandler(withProj, (*projects.Service).ListWorkspaceBranches))
	d.server.Register(rpcv1.MethodWorkspaceCreate, rpcHandler(withProj, (*projects.Service).CreateWorkspace))
	d.server.Register(rpcv1.MethodWorkspaceUpdate, rpcHandler(withProj, (*projects.Service).UpdateWorkspace))
	d.server.Register(rpcv1.MethodWorkspaceRemove, rpcHandler(withProj, (*projects.Service).RemoveWorkspace))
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
		return mapSchedulerError(err)
	}
}
