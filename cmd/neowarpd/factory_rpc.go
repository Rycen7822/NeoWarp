package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"

	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

type factoryRuntime struct {
	host     *factoryhost.Host
	caps     *factoryhost.CapabilitiesBridge
	shutOnce sync.Once
}

func (rt *factoryRuntime) Drain(ctx context.Context) error {
	if rt == nil {
		return nil
	}
	var err error
	rt.shutOnce.Do(func() {
		shutCtx := ctx
		if shutCtx == nil {
			var cancel context.CancelFunc
			shutCtx, cancel = context.WithTimeout(context.Background(), factoryhost.DefaultShutdownTimeout)
			defer cancel()
		}
		if rt.host != nil {
			err = rt.host.Drain(shutCtx)
		}
		if rt.caps != nil {
			rt.caps.DetachAll()
		}
	})
	return err
}

func (d *Daemon) registerFactoryMethods() {
	d.server.Register(rpcv1.MethodFactoryStatus, d.handleFactoryStatus)
	d.server.Register(rpcv1.MethodFactoryConfigure, d.handleFactoryConfigure)
	for _, method := range rpcv1.FactoryProxyMethods() {
		d.server.Register(method, d.makeFactoryProxyHandler(method))
	}
}

func (d *Daemon) currentFactoryRuntime() *factoryRuntime {
	if d == nil {
		return nil
	}
	d.svcMu.Lock()
	rt := d.factoryRT
	d.svcMu.Unlock()
	return rt
}

func (d *Daemon) startEnabledFactory(ctx context.Context) {
	if d == nil || d.cfg.Role == RoleTools {
		return
	}
	st := d.loadSettingsForDaemon(ctx)
	if !st.FactoryPlugin.Enabled {
		return
	}
	manifests, err := factoryhost.DiscoverManifests(d.cfg.DataDir)
	if err != nil || len(manifests) == 0 {
		if err != nil && d.logger != nil {
			d.logger.Warn("discover factory plugin manifests", "err", err)
		}
		return
	}
	if _, err := d.ensureConfiguredFactory(ctx, st.EffectiveFactoryPlugin(), manifests, nil); err != nil && d.logger != nil {
		d.logger.Warn("autostart factory plugin failed", "err", err)
	}
}

func (d *Daemon) drainFactory(ctx context.Context) {
	if d == nil {
		return
	}
	d.svcMu.Lock()
	rt := d.factoryRT
	d.factoryRT = nil
	d.svcMu.Unlock()
	if rt != nil {
		_ = rt.Drain(ctx)
	}
}

func (d *Daemon) reloadFactoryConfig(dataDir string) (string, int, error) {
	manifests, err := factoryhost.DiscoverManifests(dataDir)
	st := loadSettingsFromDataDir(context.Background(), dataDir)
	if !st.FactoryPlugin.Enabled || len(manifests) == 0 {
		shutCtx, cancel := context.WithTimeout(context.Background(), factoryhost.DefaultShutdownTimeout)
		d.drainFactory(shutCtx)
		cancel()
		return "factory", len(manifests), err
	}
	rctx, cancel := context.WithTimeout(context.Background(), factoryhost.DefaultStartupTimeout)
	defer cancel()
	_, cerr := d.ensureConfiguredFactory(rctx, st.EffectiveFactoryPlugin(), manifests, nil)
	return "factory", len(manifests), errors.Join(err, cerr)
}

func (d *Daemon) ensureFactoryRuntime(manifests []factoryv1.Manifest) (*factoryRuntime, error) {
	d.svcMu.Lock()
	defer d.svcMu.Unlock()
	if d.svcDraining || d.draining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	if d.factoryRT != nil {
		for _, m := range manifests {
			_ = d.factoryRT.host.RegisterManifest(m)
		}
		return d.factoryRT, nil
	}

	host := factoryhost.NewHost(factoryhost.HostOptions{
		DataDir: d.cfg.DataDir,
	})
	for _, m := range manifests {
		if err := host.RegisterManifest(m); err != nil {
			return nil, err
		}
	}

	var agentBackend factoryhost.AgentBackend
	if d.opts.AdapterFactory != nil {
		agentBackend = factoryhost.NewAdapterFactoryBackend(d.opts.AdapterFactory)
	} else if d.agentMgr != nil {
		agentBackend = factoryhost.NewAgentHostBackend(d.agentMgr)
	}

	caps := factoryhost.NewCapabilitiesBridge(host, factoryhost.CapabilitiesOptions{
		Agent:     agentBackend,
		Workspace: daemonFactoryWorkspaceResolver{d: d},
		OnEvent: func(_ string, ev factoryv1.FactoryEventNotification) {
			if d.server != nil && !d.draining.Load() {
				_, _ = d.server.PublishEvent("factory", rpcv1.MethodFactoryEvent, ev)
			}
		},
	})
	host.SetReverseHandlers(caps.ReverseHandlers())

	rt := &factoryRuntime{host: host, caps: caps}
	d.factoryRT = rt
	return rt, nil
}

func (d *Daemon) ensureConfiguredFactory(
	ctx context.Context,
	cfg config.FactoryPluginConfig,
	manifests []factoryv1.Manifest,
	extraSettings map[string]any,
) (*factoryRuntime, error) {
	if len(manifests) == 0 {
		return nil, &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: "factory plugin is not installed"}
	}
	rt, err := d.ensureFactoryRuntime(manifests)
	if err != nil {
		return nil, err
	}
	pluginID := selectFactoryPluginID(manifests)
	if err := rt.host.Configure(ctx, pluginID, factoryConfigureParamsFromConfig(d.cfg.DataDir, cfg, extraSettings)); err != nil {
		return nil, mapFactoryError(err)
	}
	return rt, nil
}

func (d *Daemon) handleFactoryStatus(ctx context.Context, _ json.RawMessage) (any, error) {
	st := d.loadSettingsForDaemon(ctx)
	cfg := st.EffectiveFactoryPlugin()
	manifests, _ := factoryhost.DiscoverManifests(d.cfg.DataDir)
	return d.buildFactoryStatus(cfg, manifests), nil
}

func (d *Daemon) handleFactoryConfigure(ctx context.Context, raw json.RawMessage) (any, error) {
	if d.draining.Load() || d.handoffDraining.Load() {
		return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
	}
	var params rpcv1.FactoryConfigureParams
	if err := decodeOptionalParams(raw, &params); err != nil {
		return nil, err
	}
	fs, err := config.NewFileStore(d.cfg.DataDir)
	if err != nil {
		return nil, err
	}
	st, lerr := fs.Load(ctx)
	if lerr != nil && !errors.Is(lerr, config.ErrCorruptFile) {
		return nil, lerr
	}
	next := applyFactoryConfigurePatch(st.FactoryPlugin, params)
	st.FactoryPlugin = next.Normalized()
	if err := fs.Save(ctx, st); err != nil {
		return nil, err
	}

	eff := st.EffectiveFactoryPlugin()
	manifests, merr := factoryhost.DiscoverManifests(d.cfg.DataDir)
	if !eff.Enabled {
		d.drainFactory(ctx)
		return rpcv1.FactoryConfigureResult{
			OK:     true,
			Status: d.buildFactoryStatus(eff, manifests),
		}, nil
	}
	if len(manifests) == 0 {
		msg := "factory plugin manifest not found"
		if merr != nil {
			msg = merr.Error()
		}
		return rpcv1.FactoryConfigureResult{
			OK:      false,
			Status:  d.buildFactoryStatus(eff, manifests),
			Message: msg,
		}, nil
	}
	if _, err := d.ensureConfiguredFactory(ctx, eff, manifests, params.Settings); err != nil {
		return rpcv1.FactoryConfigureResult{
			OK:      false,
			Status:  d.buildFactoryStatus(eff, manifests),
			Message: err.Error(),
		}, nil
	}
	return rpcv1.FactoryConfigureResult{
		OK:     true,
		Status: d.buildFactoryStatus(eff, manifests),
	}, nil
}

func (d *Daemon) makeFactoryProxyHandler(method string) ipc.HandlerFunc {
	return func(ctx context.Context, raw json.RawMessage) (any, error) {
		if d.draining.Load() || d.handoffDraining.Load() {
			return nil, &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: errDraining.Error()}
		}
		if err := guardFactoryDaemonCall(method, raw); err != nil {
			return nil, mapFactoryError(err)
		}
		rt := d.currentFactoryRuntime()
		pluginID := factoryhost.DefaultPluginID
		if rt == nil {
			st := d.loadSettingsForDaemon(ctx)
			if !st.FactoryPlugin.Enabled {
				return nil, &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: "factory plugin is disabled"}
			}
			manifests, merr := factoryhost.DiscoverManifests(d.cfg.DataDir)
			if merr != nil || len(manifests) == 0 {
				return nil, &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: "factory plugin is not installed"}
			}
			var err error
			rt, err = d.ensureConfiguredFactory(ctx, st.EffectiveFactoryPlugin(), manifests, nil)
			if err != nil {
				return nil, err
			}
			pluginID = selectFactoryPluginID(manifests)
		} else if list := rt.host.ListManifests(); len(list) > 0 {
			pluginID = selectFactoryPluginID(list)
		}

		var out json.RawMessage
		var params any
		if len(raw) > 0 {
			params = raw
		}
		if err := rt.host.Call(ctx, pluginID, method, params, &out); err != nil {
			return nil, mapFactoryError(err)
		}
		if len(out) == 0 {
			return map[string]any{"ok": true}, nil
		}
		return out, nil
	}
}

func guardFactoryDaemonCall(method string, raw json.RawMessage) error {
	switch method {
	case rpcv1.MethodFactoryApprovalDecide:
		var p factoryv1.ApprovalDecideParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return factoryhost.ValidateL3Caller(factoryv1.RiskL3, "")
		}
		return factoryhost.GuardApprovalDecision(p)
	case rpcv1.MethodFactoryEmergencyResume:
		var p factoryv1.EmergencyResumeParams
		if err := json.Unmarshal(raw, &p); err != nil {
			return factoryhost.ValidateL3Caller(factoryv1.RiskL3, "")
		}
		return factoryhost.GuardEmergencyResume(p)
	default:
		return nil
	}
}

func (d *Daemon) buildFactoryStatus(cfg config.FactoryPluginConfig, manifests []factoryv1.Manifest) rpcv1.FactoryStatusResult {
	res := rpcv1.FactoryStatusResult{
		Installed:             len(manifests) > 0,
		Enabled:               cfg.Enabled,
		State:                 string(factoryv1.StateDisconnected),
		SafetyPreset:          factoryv1.SafetyPreset(cfg.EffectiveSafetyPreset()),
		AllowWorkerApprovals:  cfg.AllowWorkerApprovals,
		AllowFeishuL3Approval: cfg.AllowFeishuL3Approval,
		StrictDurability:      cfg.StrictDurability,
		LitestreamMode:        cfg.LitestreamMode,
	}
	if len(manifests) > 0 {
		m := manifests[0]
		for _, item := range manifests {
			if item.ID == factoryhost.DefaultPluginID {
				m = item
				break
			}
		}
		res.PluginID = m.ID
		res.DisplayName = m.DisplayName
		res.Capabilities = m.Capabilities
		res.ConfigSchema = m.ConfigSchema
	}
	if rt := d.currentFactoryRuntime(); rt != nil {
		pid := firstNonEmptyStr(res.PluginID, factoryhost.DefaultPluginID)
		if st, ok := rt.host.Status(pid); ok {
			res.Running = st.State == factoryv1.StateConnected
			res.State = string(st.State)
			res.PID = st.PID
			res.PluginVersion = st.PluginVersion
			res.BootEpoch = st.BootEpoch
			res.EffectiveSafetyPreset = st.EffectiveSafetyPreset
			res.LastError = st.LastError
			res.Details = st.Details
			res.RestartCount = st.RestartCount
		}
	}
	return res
}

func selectFactoryPluginID(manifests []factoryv1.Manifest) string {
	for _, m := range manifests {
		if m.ID == factoryhost.DefaultPluginID {
			return m.ID
		}
	}
	if len(manifests) > 0 {
		return manifests[0].ID
	}
	return factoryhost.DefaultPluginID
}

func applyFactoryConfigurePatch(prev config.FactoryPluginConfig, p rpcv1.FactoryConfigureParams) config.FactoryPluginConfig {
	out := prev
	if p.Enabled != nil {
		out.Enabled = *p.Enabled
	}
	if p.SafetyPreset != nil {
		out.SafetyPreset = string(*p.SafetyPreset)
	}
	if p.AllowWorkerApprovals != nil {
		out.AllowWorkerApprovals = *p.AllowWorkerApprovals
	}
	if p.AllowFeishuL3Approval != nil {
		out.AllowFeishuL3Approval = *p.AllowFeishuL3Approval
	}
	if p.StrictDurability != nil {
		out.StrictDurability = *p.StrictDurability
	}
	if p.LitestreamMode != nil {
		out.LitestreamMode = *p.LitestreamMode
	}
	if p.DefaultMaxConcurrent != nil {
		out.DefaultMaxConcurrent = *p.DefaultMaxConcurrent
	}
	if p.DefaultMonthlyWeightedTokens != nil {
		out.DefaultMonthlyWeightedTokens = *p.DefaultMonthlyWeightedTokens
	}
	if p.DefaultMonthlyTurns != nil {
		out.DefaultMonthlyTurns = *p.DefaultMonthlyTurns
	}
	if p.PricingTablePath != nil {
		out.PricingTablePath = *p.PricingTablePath
	}
	return out
}

func factoryConfigureParamsFromConfig(
	dataDir string,
	cfg config.FactoryPluginConfig,
	extraSettings map[string]any,
) factoryv1.ConfigureParams {
	return factoryv1.ConfigureParams{
		Enabled:                      cfg.Enabled,
		DataDir:                      dataDir,
		SafetyPreset:                 factoryv1.SafetyPreset(cfg.EffectiveSafetyPreset()),
		AllowWorkerApprovals:         cfg.AllowWorkerApprovals,
		AllowFeishuL3Approval:        cfg.AllowFeishuL3Approval,
		StrictDurability:             cfg.StrictDurability,
		LitestreamMode:               cfg.LitestreamMode,
		DefaultMaxConcurrent:         cfg.EffectiveMaxConcurrent(),
		DefaultMonthlyWeightedTokens: cfg.EffectiveMonthlyWeightedTokens(),
		DefaultMonthlyTurns:          cfg.EffectiveMonthlyTurns(),
		PricingTablePath:             cfg.PricingTablePath,
		Settings:                     extraSettings,
	}
}

func mapFactoryError(err error) error {
	if err == nil {
		return nil
	}
	var rpcErr *rpcv1.Error
	if errors.As(err, &rpcErr) {
		return rpcErr
	}
	if code := factoryhost.StatusCode(err); code != 0 {
		return &rpcv1.Error{Code: code, Message: err.Error()}
	}
	if errors.Is(err, factoryhost.ErrPluginNotFound) || errors.Is(err, factoryhost.ErrPluginNotRunning) {
		return &rpcv1.Error{Code: rpcv1.CodeUnsupportedCapability, Message: err.Error()}
	}
	if errors.Is(err, factoryhost.ErrHostClosed) {
		return &rpcv1.Error{Code: rpcv1.CodePluginDraining, Message: err.Error()}
	}
	return err
}

type daemonFactoryWorkspaceResolver struct {
	d *Daemon
}

func (r daemonFactoryWorkspaceResolver) ResolveWorkspace(ctx context.Context, rawPath string) (factoryhost.WorkspaceTarget, error) {
	trimmed := strings.TrimSpace(rawPath)
	if wspath.IsWSLUNC(trimmed) {
		distro, linuxPath, ok := parseWSLUNCPath(trimmed)
		if !ok {
			return factoryhost.WorkspaceTarget{}, wsgit.ErrWSLDirectScanForbidden
		}
		wslGit, err := projects.NewWSLGitService(distro)
		if err != nil {
			return factoryhost.WorkspaceTarget{}, err
		}
		return factoryhost.WorkspaceTarget{
			Git:    wslGit,
			Host:   workspace.Host{Kind: workspace.HostWSL, ID: workspace.HostID(distro), Distro: distro},
			Runner: newWSLWorkspaceRunner(distro),
			Root:   linuxPath,
		}, nil
	}
	if envID, remotePath, ok := parseSSHWorkspaceRef(trimmed); ok && r.d != nil {
		return r.resolveSSHWorkspace(ctx, envID, remotePath)
	}
	resolved, err := pathguard.ResolveRootDir(trimmed, "workspace")
	if err != nil {
		return factoryhost.WorkspaceTarget{}, err
	}
	localGit := wsgit.NewLocalService()
	return factoryhost.WorkspaceTarget{
		Git:  localGit,
		Host: localGit.Host(),
		Root: resolved,
	}, nil
}

func (r daemonFactoryWorkspaceResolver) resolveSSHWorkspace(
	ctx context.Context,
	envID, remotePath string,
) (factoryhost.WorkspaceTarget, error) {
	projSvc, err := r.d.ensureProjectsService(ctx)
	if err != nil {
		return factoryhost.WorkspaceTarget{}, err
	}
	list, err := projSvc.ListEnvironments(ctx)
	if err != nil {
		return factoryhost.WorkspaceTarget{}, err
	}
	var cfg *projects.SSHConfig
	for _, env := range list.Environments {
		if env.Kind == projects.EnvKindSSH && env.SSHConfig != nil &&
			(strings.EqualFold(env.ID, envID) || strings.EqualFold(env.ID, "ssh:"+envID)) {
			cp := *env.SSHConfig
			cfg = &cp
			break
		}
	}
	if cfg == nil {
		return factoryhost.WorkspaceTarget{}, projects.ErrNotFound
	}
	if err := projects.ValidateSSHConfig(*cfg); err != nil {
		return factoryhost.WorkspaceTarget{}, err
	}
	runner := newSSHWorkspaceRunner(*cfg)
	host := workspace.Host{Kind: workspace.HostRemote, ID: workspace.HostID(envID)}
	svc, err := wsgit.NewService(wsgit.Options{Host: host, Runner: runner})
	if err != nil {
		return factoryhost.WorkspaceTarget{}, err
	}
	return factoryhost.WorkspaceTarget{Git: svc, Host: host, Runner: runner, Root: remotePath}, nil
}

func parseSSHWorkspaceRef(raw string) (string, string, bool) {
	if !strings.HasPrefix(strings.ToLower(raw), "ssh://") {
		return "", "", false
	}
	rest := raw[len("ssh://"):]
	idx := strings.IndexByte(rest, '/')
	if idx <= 0 {
		return "", "", false
	}
	envID := strings.TrimSpace(rest[:idx])
	remotePath := rest[idx:]
	if envID == "" || strings.Contains(remotePath, "..") || strings.ContainsAny(remotePath, "\x00\r\n") {
		return "", "", false
	}
	return envID, remotePath, true
}

func newWSLWorkspaceRunner(distro string) wsgit.RunnerExecutor {
	return wsgit.RunnerExecutorFunc(func(ctx context.Context, req wsgit.ExecRequest) (wsgit.ExecResult, error) {
		args := []string{"-d", distro}
		if strings.TrimSpace(req.Root) != "" {
			args = append(args, "--cd", req.Root)
		}
		args = append(args, "--")
		if len(req.Env) > 0 {
			args = append(args, "env")
			args = append(args, req.Env...)
		}
		args = append(args, req.Argv...)
		return runHiddenSubprocess(ctx, "wsl.exe", args, req.MaxBytes)
	})
}

func newSSHWorkspaceRunner(cfg projects.SSHConfig) wsgit.RunnerExecutor {
	return wsgit.RunnerExecutorFunc(func(ctx context.Context, req wsgit.ExecRequest) (wsgit.ExecResult, error) {
		args := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10"}
		if cfg.Port > 0 {
			args = append(args, "-p", strconv.Itoa(cfg.Port))
		}
		if strings.TrimSpace(cfg.IdentityFile) != "" {
			args = append(args, "-i", cfg.IdentityFile)
		}
		if strings.TrimSpace(cfg.ProxyJump) != "" {
			args = append(args, "-J", cfg.ProxyJump)
		}
		target := cfg.Host
		if strings.TrimSpace(cfg.User) != "" {
			target = cfg.User + "@" + target
		}
		var parts []string
		if strings.TrimSpace(req.Root) != "" {
			parts = append(parts, "cd -- "+quotePOSIX(req.Root))
		}
		cmdParts := make([]string, 0, len(req.Env)+len(req.Argv)+1)
		if len(req.Env) > 0 {
			cmdParts = append(cmdParts, "env")
			for _, kv := range req.Env {
				cmdParts = append(cmdParts, quotePOSIX(kv))
			}
		}
		for _, a := range req.Argv {
			cmdParts = append(cmdParts, quotePOSIX(a))
		}
		parts = append(parts, strings.Join(cmdParts, " "))
		args = append(args, "--", target, strings.Join(parts, " && "))
		return runHiddenSubprocess(ctx, "ssh", args, req.MaxBytes)
	})
}

func quotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

type boundedSubprocessBuf struct {
	buf        bytes.Buffer
	limit      int
	truncated  bool
	onTruncate func()
}

func (b *boundedSubprocessBuf) Write(p []byte) (int, error) {
	if b.limit <= 0 {
		return b.buf.Write(p)
	}
	rem := b.limit - b.buf.Len()
	if len(p) <= rem {
		return b.buf.Write(p)
	}
	if rem > 0 {
		_, _ = b.buf.Write(p[:rem])
	}
	if !b.truncated {
		b.truncated = true
		if b.onTruncate != nil {
			b.onTruncate()
		}
	}
	return len(p), nil
}

func runHiddenSubprocess(ctx context.Context, bin string, args []string, maxBytes int) (wsgit.ExecResult, error) {
	if maxBytes <= 0 {
		maxBytes = 1 << 20
	}
	cmdCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(cmdCtx, bin, args...)
	procutil.HideWindow(cmd)
	cmd.Env = os.Environ()
	stdout := &boundedSubprocessBuf{limit: maxBytes, onTruncate: cancel}
	stderr := &boundedSubprocessBuf{limit: 64 << 10}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	res := wsgit.ExecResult{
		Stdout:    stdout.buf.Bytes(),
		Stderr:    stderr.buf.Bytes(),
		Truncated: stdout.truncated,
	}
	if stdout.truncated {
		return res, nil
	}
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
			return res, nil
		}
		return res, err
	}
	return res, nil
}

func parseWSLUNCPath(raw string) (string, string, bool) {
	norm := strings.ReplaceAll(pathguard.StripWinExtendedPrefix(strings.TrimSpace(raw)), `\`, "/")
	norm = strings.TrimPrefix(norm, "//")
	parts := strings.SplitN(norm, "/", 3)
	if len(parts) < 3 {
		return "", "", false
	}
	host := strings.ToLower(parts[0])
	if host != "wsl$" && host != "wsl.localhost" {
		return "", "", false
	}
	distro := strings.TrimSpace(parts[1])
	rest := "/" + strings.TrimPrefix(parts[2], "/")
	if distro == "" || strings.Contains(rest, "..") {
		return "", "", false
	}
	return distro, rest, true
}
