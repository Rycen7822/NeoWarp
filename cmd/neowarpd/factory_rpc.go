package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	bothome "github.com/Rycen7822/NeoWarp/core/bots/home"
	"github.com/Rycen7822/NeoWarp/core/bots/relay"
	"github.com/Rycen7822/NeoWarp/core/channels"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters"
	"github.com/Rycen7822/NeoWarp/core/chat/adapters/jsonlrpc"
	"github.com/Rycen7822/NeoWarp/core/factoryhost"
	"github.com/Rycen7822/NeoWarp/core/projects"
	"github.com/Rycen7822/NeoWarp/core/workspace"
	wsgit "github.com/Rycen7822/NeoWarp/core/workspace/git"
	wspath "github.com/Rycen7822/NeoWarp/core/workspace/path"
	"github.com/Rycen7822/NeoWarp/platform/config"
	"github.com/Rycen7822/NeoWarp/platform/ipc"
	"github.com/Rycen7822/NeoWarp/platform/pathguard"
	"github.com/Rycen7822/NeoWarp/platform/procutil"
	"github.com/Rycen7822/NeoWarp/protocol/channelv1"
	"github.com/Rycen7822/NeoWarp/protocol/factoryv1"
	"github.com/Rycen7822/NeoWarp/protocol/rpcv1"
)

const factoryChannelApprovalCap = 1024

var daemonFactoryMCPBridges sync.Map

type factoryChannelApprovalMeta struct {
	ApprovalID string
	FactoryID  string
	RunID      string
	StageID    string
	RiskLevel  factoryv1.RiskLevel
	PluginID   string
}

type factoryRuntime struct {
	host             *factoryhost.Host
	caps             *factoryhost.CapabilitiesBridge
	credStore        *relay.CredentialStore
	approvalsMu      sync.Mutex
	pendingApprovals map[string]factoryChannelApprovalMeta
	pushedApprovals  map[string]json.RawMessage
	shutOnce         sync.Once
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
	d.closeFactoryBotMCPBridge()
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

	var sealer relay.Sealer
	if d.opts.ChannelSecretSealer != nil {
		sealer = d.opts.ChannelSecretSealer
	}
	rt := &factoryRuntime{
		host:             host,
		credStore:        relay.NewCredentialStore(d.cfg.DataDir, sealer),
		pendingApprovals: make(map[string]factoryChannelApprovalMeta),
		pushedApprovals:  make(map[string]json.RawMessage),
	}

	caps := factoryhost.NewCapabilitiesBridge(host, factoryhost.CapabilitiesOptions{
		Agent:        agentBackend,
		Workspace:    daemonFactoryWorkspaceResolver{d: d},
		SecretLookup: d.makeFactorySecretLookup(rt),
		OnEvent: func(_ string, ev factoryv1.FactoryEventNotification) {
			if d.server != nil && !d.draining.Load() {
				_, _ = d.server.PublishEvent("factory", rpcv1.MethodFactoryEvent, ev)
			}
		},
		OnChannelPromptApproval: d.makeFactoryChannelPromptHandler(rt),
		OnBoardPublishSummary:   d.handleFactoryBoardPublishSummary,
	})
	host.SetReverseHandlers(caps.ReverseHandlers())
	rt.caps = caps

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
		d.syncAllBotSkills(ctx)
		d.markBotSessionsMCPDirty("")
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
	d.invalidateFactoryBotMCPBridge()
	d.syncAllBotSkills(ctx)
	d.markBotSessionsMCPDirty("")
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

func (d *Daemon) factoryBotSupervisorOptions(ctx context.Context) factoryhost.BotSupervisorOptions {
	if d == nil {
		return factoryhost.BotSupervisorOptions{}
	}
	cfg := d.loadSettingsForDaemon(ctx).EffectiveFactoryPlugin()
	return factoryhost.BotSupervisorOptions{
		DataDir:              d.cfg.DataDir,
		BotsEnabled:          !d.botsSuspended.Load(),
		FactoryEnabled:       cfg.Enabled,
		AllowWorkerApprovals: cfg.AllowWorkerApprovals,
	}
}

func (d *Daemon) resolveFactoryBotMCPSpec(
	ctx context.Context,
	botID, botName, sessionID string,
) (adapters.MCPServerSpec, bool) {
	return factoryhost.ResolveBotMCPServer(d.factoryBotSupervisorOptions(ctx), factoryhost.BotCallerContext{
		BotID:     botID,
		BotName:   botName,
		SessionID: sessionID,
	})
}

func (d *Daemon) resolveFactoryBotSkillDirs(ctx context.Context) []string {
	return factoryhost.ResolveBotSkillDirs(d.factoryBotSupervisorOptions(ctx))
}

func (d *Daemon) ensureFactoryBotMCPBridge() *factoryhost.BotMCPHTTPBridge {
	if v, ok := daemonFactoryMCPBridges.Load(d); ok {
		return v.(*factoryhost.BotMCPHTTPBridge)
	}
	candidate := factoryhost.NewBotMCPHTTPBridge(d.factoryBotSupervisorOptions)
	actual, loaded := daemonFactoryMCPBridges.LoadOrStore(d, candidate)
	if loaded {
		candidate.Close()
		return actual.(*factoryhost.BotMCPHTTPBridge)
	}
	return candidate
}

func (d *Daemon) invalidateFactoryBotMCPBridge() {
	if v, ok := daemonFactoryMCPBridges.Load(d); ok {
		v.(*factoryhost.BotMCPHTTPBridge).Invalidate()
	}
}

func (d *Daemon) closeFactoryBotMCPBridge() {
	if v, ok := daemonFactoryMCPBridges.LoadAndDelete(d); ok {
		v.(*factoryhost.BotMCPHTTPBridge).Close()
	}
}

func (d *Daemon) serveBotOrFactoryProcessHTTP(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	owner, processID string,
	body []byte,
	isAgy bool,
) error {
	if strings.TrimSpace(processID) == factoryhost.BotMCPProcessID {
		return d.ensureFactoryBotMCPBridge().ServeProcessHTTP(ctx, w, r, owner, processID, body, isAgy)
	}
	return d.ensureBotPluginBridge().ServeProcessHTTP(ctx, w, r, owner, processID, body, isAgy)
}

func (d *Daemon) makeFactorySecretLookup(rt *factoryRuntime) factoryhost.SecretLookupFunc {
	return func(_ context.Context, req factoryv1.HostSecretLookupParams) (factoryv1.HostSecretLookupResult, error) {
		scope := strings.ToLower(strings.TrimSpace(req.Scope))
		key := strings.TrimSpace(req.Key)
		if scope == "" || key == "" {
			return factoryv1.HostSecretLookupResult{}, nil
		}
		if rt != nil && rt.credStore != nil {
			factoryDir := filepath.Join(d.cfg.DataDir, "factory")
			for _, targetURL := range []string{"factory://secret/" + scope, "factory://secret"} {
				entry, err := rt.credStore.GetHeaders(factoryDir, key, targetURL)
				if err != nil || entry == nil {
					continue
				}
				if val := extractFactorySecretHeader(entry.Headers, key); val != "" {
					return factoryv1.HostSecretLookupResult{Found: true, Value: val}, nil
				}
			}
		}
		vault := d.botUIRuntime().secrets
		for _, botScope := range []string{"factory:" + scope, "factory"} {
			if val, _, err := vault.Consume(botScope, "", key); err == nil && val != "" {
				return factoryv1.HostSecretLookupResult{Found: true, Value: val}, nil
			}
		}
		return factoryv1.HostSecretLookupResult{Found: false}, nil
	}
}

func extractFactorySecretHeader(headers map[string]string, key string) string {
	for _, k := range []string{"value", key, "Authorization", "authorization"} {
		if v := strings.TrimSpace(headers[k]); v != "" {
			return v
		}
	}
	return ""
}

func (d *Daemon) makeFactoryChannelPromptHandler(
	rt *factoryRuntime,
) factoryhost.ReverseCallHandler[factoryv1.HostChannelPromptApprovalParams, factoryv1.HostChannelPromptApprovalResult] {
	return func(
		ctx context.Context,
		pluginID string,
		params factoryv1.HostChannelPromptApprovalParams,
	) (factoryv1.HostChannelPromptApprovalResult, error) {
		approvalID := strings.TrimSpace(params.ApprovalID)
		if approvalID == "" {
			return factoryv1.HostChannelPromptApprovalResult{}, &jsonlrpc.RPCError{
				Code:    factoryv1.ErrCodeInvalidParams,
				Message: "approval_id is required",
			}
		}
		risk := params.RiskLevel
		if !risk.Valid() {
			risk = factoryv1.RiskL3
		}
		rt.recordPendingApproval(factoryChannelApprovalMeta{
			ApprovalID: approvalID,
			FactoryID:  strings.TrimSpace(params.FactoryID),
			RunID:      strings.TrimSpace(params.RunID),
			StageID:    strings.TrimSpace(params.StageID),
			RiskLevel:  risk,
			PluginID:   firstNonEmptyStr(pluginID, factoryhost.DefaultPluginID),
		})

		settings := d.loadSettingsForDaemon(ctx)
		chRT := d.currentChannelsRuntime()
		if chRT == nil && hasEnabledChannelConfig(settings.Channels, params.ChannelID) {
			var err error
			chRT, err = d.ensureChannelsRuntime(ctx)
			if err != nil {
				return factoryv1.HostChannelPromptApprovalResult{Delivered: false, Reason: err.Error()}, nil
			}
		}
		if chRT == nil || chRT.host == nil {
			return factoryv1.HostChannelPromptApprovalResult{
				Delivered: false,
				Reason:    "channels runtime unavailable",
			}, nil
		}

		targets := d.resolveFactoryChannelTargets(ctx, chRT, settings.Channels, params.ChannelID, params.ExternalThreadID)
		if len(targets) == 0 {
			return factoryv1.HostChannelPromptApprovalResult{
				Delivered: false,
				Reason:    "no bound channel threads",
			}, nil
		}

		facCfg := settings.EffectiveFactoryPlugin()
		title := firstNonEmptyStr(
			params.Title,
			fmt.Sprintf("Factory Approval [%s] · %s", risk, firstNonEmptyStr(params.FactoryID, "factory")),
		)
		summary := buildFactoryApprovalCardSummary(params, risk, facCfg.AllowFeishuL3Approval)
		actionID := firstNonEmptyStr(params.StageID, "factory.approval")
		cardParams := map[string]any{
			"approval_id": approvalID,
			"factory_id":  strings.TrimSpace(params.FactoryID),
			"risk_level":  string(risk),
			"source":      "factory",
		}
		if rid := strings.TrimSpace(params.RunID); rid != "" {
			cardParams["run_id"] = rid
		}
		if sid := strings.TrimSpace(params.StageID); sid != "" {
			cardParams["stage_id"] = sid
		}

		var (
			firstRef  json.RawMessage
			delivered bool
			allDup    = true
			lastErr   error
		)
		for _, target := range targets {
			pushKey := approvalID + "\x00" + target.ChannelID + "\x00" + target.ExternalThreadID
			if prevRef, dup := rt.lookupPushedApproval(pushKey); dup {
				if len(firstRef) == 0 {
					firstRef = prevRef
				}
				delivered = true
				continue
			}
			allDup = false
			res, err := chRT.host.PromptApproval(ctx, target.ChannelID, channelv1.ApprovalPromptParams{
				ApprovalID:       approvalID,
				ExternalThreadID: target.ExternalThreadID,
				Title:            title,
				Summary:          summary,
				RiskLevel:        mapFactoryRiskToChannelRisk(risk),
				ActionID:         actionID,
				ExpiresAt:        strings.TrimSpace(params.ExpiresAt),
				Params:           cardParams,
			})
			if err != nil {
				lastErr = err
				continue
			}
			rt.recordPushedApproval(pushKey, res.ExternalRef)
			if len(firstRef) == 0 {
				firstRef = res.ExternalRef
			}
			delivered = true
		}
		if !delivered {
			reason := "channel approval delivery failed"
			if lastErr != nil {
				reason = lastErr.Error()
			}
			return factoryv1.HostChannelPromptApprovalResult{Delivered: false, Reason: reason}, nil
		}
		reason := ""
		if allDup {
			reason = "already_delivered"
		}
		return factoryv1.HostChannelPromptApprovalResult{
			Delivered:   true,
			ExternalRef: firstRef,
			Reason:      reason,
		}, nil
	}
}

func (rt *factoryRuntime) recordPendingApproval(meta factoryChannelApprovalMeta) {
	if rt == nil || meta.ApprovalID == "" {
		return
	}
	rt.approvalsMu.Lock()
	if rt.pendingApprovals == nil {
		rt.pendingApprovals = make(map[string]factoryChannelApprovalMeta)
	}
	if len(rt.pendingApprovals) >= factoryChannelApprovalCap {
		clear(rt.pendingApprovals)
	}
	rt.pendingApprovals[meta.ApprovalID] = meta
	rt.approvalsMu.Unlock()
}

func (rt *factoryRuntime) lookupPendingApproval(approvalID string) (factoryChannelApprovalMeta, bool) {
	if rt == nil || approvalID == "" {
		return factoryChannelApprovalMeta{}, false
	}
	rt.approvalsMu.Lock()
	meta, ok := rt.pendingApprovals[approvalID]
	rt.approvalsMu.Unlock()
	return meta, ok
}

func (rt *factoryRuntime) clearPendingApproval(approvalID string) {
	if rt == nil || approvalID == "" {
		return
	}
	rt.approvalsMu.Lock()
	delete(rt.pendingApprovals, approvalID)
	rt.approvalsMu.Unlock()
}

func (rt *factoryRuntime) lookupPushedApproval(key string) (json.RawMessage, bool) {
	if rt == nil || key == "" {
		return nil, false
	}
	rt.approvalsMu.Lock()
	ref, ok := rt.pushedApprovals[key]
	rt.approvalsMu.Unlock()
	return ref, ok
}

func (rt *factoryRuntime) recordPushedApproval(key string, ref json.RawMessage) {
	if rt == nil || key == "" {
		return
	}
	rt.approvalsMu.Lock()
	if rt.pushedApprovals == nil {
		rt.pushedApprovals = make(map[string]json.RawMessage)
	}
	if len(rt.pushedApprovals) >= factoryChannelApprovalCap {
		clear(rt.pushedApprovals)
	}
	rt.pushedApprovals[key] = slices.Clone(ref)
	rt.approvalsMu.Unlock()
}

func hasEnabledChannelConfig(cfgs map[string]config.ChannelConfig, requestedChannel string) bool {
	want := strings.ToLower(strings.TrimSpace(requestedChannel))
	if want != "" {
		return cfgs[want].Enabled
	}
	for _, cfg := range cfgs {
		if cfg.Enabled {
			return true
		}
	}
	return false
}

func (d *Daemon) resolveFactoryChannelTargets(
	ctx context.Context,
	chRT *channelsRuntime,
	cfgs map[string]config.ChannelConfig,
	requestedChannel, requestedThread string,
) []botChannelTarget {
	wantCh := strings.ToLower(strings.TrimSpace(requestedChannel))
	wantThread := strings.TrimSpace(requestedThread)
	seen := make(map[string]struct{})
	var targets []botChannelTarget
	addTarget := func(cid, tid string) {
		c := strings.ToLower(strings.TrimSpace(cid))
		t := strings.TrimSpace(tid)
		if c == "" || t == "" {
			return
		}
		if cfg, ok := cfgs[c]; ok && !cfg.Enabled {
			return
		}
		key := c + "\x00" + t
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		targets = append(targets, botChannelTarget{ChannelID: c, ExternalThreadID: t})
	}

	if wantCh != "" && wantThread != "" {
		addTarget(wantCh, wantThread)
		return targets
	}

	var chIDs []string
	if wantCh != "" {
		chIDs = []string{wantCh}
	} else {
		for cid, cfg := range cfgs {
			if cfg.Enabled {
				chIDs = append(chIDs, strings.ToLower(strings.TrimSpace(cid)))
			}
		}
		slices.Sort(chIDs)
	}
	if len(chIDs) == 0 || chRT.store == nil {
		return nil
	}

	for _, cid := range chIDs {
		if bindings, err := chRT.store.ListChatBindings(ctx, cid); err == nil {
			for _, b := range bindings {
				tid := strings.TrimSpace(b.ExternalThreadID)
				if wantThread == "" || tid == wantThread {
					addTarget(cid, tid)
				}
			}
		}
		if surfaces, err := chRT.store.ListSurfaces(ctx, cid); err == nil {
			for _, s := range surfaces {
				tid := strings.TrimSpace(s.ExternalThreadID)
				if wantThread == "" || tid == wantThread {
					addTarget(cid, tid)
				}
			}
		}
	}
	return targets
}

func mapFactoryRiskToChannelRisk(risk factoryv1.RiskLevel) string {
	switch risk {
	case factoryv1.RiskL3:
		return "high"
	case factoryv1.RiskL2:
		return "medium"
	default:
		return "low"
	}
}

func buildFactoryApprovalCardSummary(
	params factoryv1.HostChannelPromptApprovalParams,
	risk factoryv1.RiskLevel,
	allowFeishuL3 bool,
) string {
	var parts []string
	if s := strings.TrimSpace(params.Summary); s != "" {
		parts = append(parts, s)
	}
	var meta []string
	if fid := strings.TrimSpace(params.FactoryID); fid != "" {
		meta = append(meta, "Factory: `"+fid+"`")
	}
	if rid := strings.TrimSpace(params.RunID); rid != "" {
		meta = append(meta, "Run: `"+rid+"`")
	}
	if sid := strings.TrimSpace(params.StageID); sid != "" {
		meta = append(meta, "Stage: `"+sid+"`")
	}
	meta = append(meta, "Tier: `"+string(risk)+"`")
	parts = append(parts, strings.Join(meta, " · "))
	if risk == factoryv1.RiskL3 && !allowFeishuL3 {
		parts = append(parts, "L3 approval requires NeoWarp desktop confirmation (enable allow_feishu_l3_approval to permit remote approval).")
	}
	return strings.Join(parts, "\n\n")
}

func (d *Daemon) tryResolveFactoryChannelApproval(
	ctx context.Context,
	req channels.ApprovalDecisionRequest,
) (bool, error) {
	approvalID := strings.TrimSpace(req.ApprovalID)
	if d == nil || approvalID == "" {
		return false, nil
	}
	rt := d.currentFactoryRuntime()
	if rt == nil || rt.host == nil {
		return false, nil
	}

	meta, ok := rt.lookupPendingApproval(approvalID)
	if !ok {
		if pol := d.policyEngine(); pol != nil {
			if _, isPolicy := pol.GetApproval(approvalID); isPolicy {
				return false, nil
			}
		}
		pluginID := selectFactoryPluginID(rt.host.ListManifests())
		var listRes factoryv1.ApprovalListResult
		if err := rt.host.Call(ctx, pluginID, factoryv1.MethodFactoryApprovalList, factoryv1.ApprovalListParams{
			Status: "pending",
		}, &listRes); err != nil {
			return false, nil
		}
		for _, rec := range listRes.Approvals {
			if strings.TrimSpace(rec.ApprovalID) == approvalID {
				meta = factoryChannelApprovalMeta{
					ApprovalID: approvalID,
					FactoryID:  rec.FactoryID,
					RunID:      rec.RunID,
					RiskLevel:  rec.RiskLevel,
					PluginID:   pluginID,
				}
				ok = true
				break
			}
		}
		if !ok {
			return false, nil
		}
	}

	risk := meta.RiskLevel
	if !risk.Valid() {
		risk = factoryv1.RiskL3
	}
	facCfg := d.loadSettingsForDaemon(ctx).EffectiveFactoryPlugin()
	if risk == factoryv1.RiskL3 && !facCfg.AllowFeishuL3Approval {
		return true, errors.New("L3 factory approval requires NeoWarp desktop confirmation")
	}

	cid := strings.ToLower(strings.TrimSpace(req.ChannelID))
	sender := strings.TrimSpace(req.SenderID)
	actor := fmt.Sprintf("channel:%s:%s", cid, sender)
	decision := factoryv1.DecisionReject
	if req.Approve {
		decision = factoryv1.DecisionApprove
	}
	pluginID := firstNonEmptyStr(meta.PluginID, selectFactoryPluginID(rt.host.ListManifests()))
	_, err := rt.host.DecideApproval(ctx, pluginID, factoryv1.ApprovalDecideParams{
		ApprovalID: approvalID,
		Decision:   decision,
		RiskLevel:  risk,
		CallerKind: factoryv1.CallerHumanChannel,
		Actor:      actor,
		Comment:    strings.TrimSpace(req.Reason),
	})
	if err != nil {
		return true, mapFactoryError(err)
	}
	rt.clearPendingApproval(approvalID)
	if d.server != nil {
		_, _ = d.server.PublishEvent("approval", "approval.resolved", map[string]any{
			"request_id": approvalID,
			"approved":   req.Approve,
			"actor":      actor,
			"reason":     req.Reason,
			"source":     "factory",
			"risk_level": string(risk),
		})
	}
	return true, nil
}

func (d *Daemon) handleFactoryBoardPublishSummary(
	ctx context.Context,
	_ string,
	params factoryv1.HostBoardPublishSummaryParams,
) (factoryv1.HostBoardPublishSummaryResult, error) {
	dataDir, err := d.surfaceDataDir()
	if err != nil || strings.TrimSpace(dataDir) == "" {
		dataDir = d.cfg.DataDir
	}
	boardID := factorySummaryBoardID(params.FactoryID)
	title := firstNonEmptyStr(params.Title, "Factory · "+firstNonEmptyStr(params.FactoryID, "default"))
	status := firstNonEmptyStr(params.Status, "idle")
	src := renderFactorySummaryOpenUI(title, status, params)
	state := map[string]any{
		"factory_id":            strings.TrimSpace(params.FactoryID),
		"status":                status,
		"active_runs":           params.ActiveRuns,
		"pending_approvals":     params.PendingApprovals,
		"weighted_tokens_used":  params.WeightedTokensUsed,
		"weighted_tokens_limit": params.WeightedTokensLimit,
		"turns_used":            params.TurnsUsed,
		"turns_limit":           params.TurnsLimit,
	}
	saved, err := bothome.PinBoard(dataDir, bothome.BoardRecord{
		ID:           boardID,
		Title:        title,
		Subtitle:     status,
		TemplateID:   "factory-summary",
		OpenUISource: src,
		State:        state,
	})
	if err != nil {
		return factoryv1.HostBoardPublishSummaryResult{}, err
	}
	d.pushDesktopBoardSync()
	d.syncWatchedFactoryBoardSurfaces(ctx, saved.ID)
	return factoryv1.HostBoardPublishSummaryResult{
		OK:        true,
		SurfaceID: saved.ID,
	}, nil
}

func (d *Daemon) syncWatchedFactoryBoardSurfaces(ctx context.Context, boardID string) {
	chRT := d.currentChannelsRuntime()
	if chRT == nil || chRT.watch == nil || strings.TrimSpace(boardID) == "" {
		return
	}
	watches, err := chRT.watch.ListWatches(ctx, "")
	if err != nil || len(watches) == 0 {
		return
	}
	var matched []string
	for _, w := range watches {
		if !w.Paused && strings.EqualFold(w.SourceKind, "board") && w.SourceID == boardID {
			matched = append(matched, w.SurfaceID)
		}
	}
	if len(matched) == 0 {
		return
	}
	parentCtx := chRT.lifeCtx
	if parentCtx == nil {
		parentCtx = context.Background()
	}
	go func() {
		syncCtx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
		defer cancel()
		for _, sid := range matched {
			if syncCtx.Err() != nil {
				return
			}
			_, _ = chRT.watch.SyncSurface(syncCtx, sid, false)
		}
	}()
}

func factorySummaryBoardID(factoryID string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(factoryID)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash && b.Len() > 0 {
			b.WriteByte('-')
			prevDash = true
		}
		if b.Len() >= 36 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "default"
	}
	return "factory-" + slug
}

func renderFactorySummaryOpenUI(title, status string, p factoryv1.HostBoardPublishSummaryParams) string {
	items := []string{
		fmt.Sprintf("  Stat(%s, %s)", strconv.Quote("Status"), strconv.Quote(status)),
		fmt.Sprintf("  Stat(%s, %d)", strconv.Quote("Active Runs"), p.ActiveRuns),
		fmt.Sprintf("  Stat(%s, %d)", strconv.Quote("Pending Approvals"), p.PendingApprovals),
	}
	if p.WeightedTokensLimit > 0 || p.WeightedTokensUsed > 0 {
		val := strconv.FormatInt(p.WeightedTokensUsed, 10)
		if p.WeightedTokensLimit > 0 {
			val = fmt.Sprintf("%d / %d", p.WeightedTokensUsed, p.WeightedTokensLimit)
		}
		items = append(items, fmt.Sprintf("  Stat(%s, %s)", strconv.Quote("Weighted Tokens"), strconv.Quote(val)))
	}
	if p.TurnsLimit > 0 || p.TurnsUsed > 0 {
		val := strconv.FormatInt(p.TurnsUsed, 10)
		if p.TurnsLimit > 0 {
			val = fmt.Sprintf("%d / %d", p.TurnsUsed, p.TurnsLimit)
		}
		items = append(items, fmt.Sprintf("  Stat(%s, %s)", strconv.Quote("Turns"), strconv.Quote(val)))
	}
	if md := strings.TrimSpace(p.SummaryMarkdown); md != "" {
		items = append(items, fmt.Sprintf("  Markdown(%s)", strconv.Quote(md)))
	}
	return fmt.Sprintf("root = Card(%s, [\n%s\n])", strconv.Quote(title), strings.Join(items, ",\n"))
}
